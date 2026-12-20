// Package engine is the watcher: the startup scan, live folder watching, the
// safety sweep, the retry queue and the parallel upload pool. One goroutine (the
// main loop) owns all queue state; uploads run on their own goroutines and
// report back over a channel. It is the Go port of Update-UploadPool and the
// main loop in WatchAndUpload.ps1 / google-unlimited.sh.
package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"googleunlimited/internal/dedup"
	"googleunlimited/internal/media"
	"googleunlimited/internal/redact"
	"googleunlimited/internal/scan"
	"googleunlimited/internal/state"
	"googleunlimited/internal/store"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
	"googleunlimited/internal/watch"
)

// Timings and limits (the scripts' values).
var (
	MaxRetry       = 3
	ReadyTimeout   = 90 * time.Second
	ReadyRecheck   = 2 * time.Second
	RetryFlush     = 30 * time.Second
	SweepInterval  = 15 * time.Minute
	OverflowSweep  = 30 * time.Second // earliest sweep after a watcher overflow
	StateInterval  = 2 * time.Second
	PanelInterval  = 250 * time.Millisecond
	PlainInterval  = 15 * time.Second
	Debounce       = 1500 * time.Millisecond
	LogRetention   = 30 // days
	StaleTempAfter = 6 * time.Hour
)

// Config describes one watcher run.
type Config struct {
	Home           string   // install folder (holds the state file)
	WatchDirs      []string // folders to watch (already expanded)
	Jobs           int      // parallel uploads
	ScanThreads    int
	Force          bool   // resync: upload everything, even if recorded
	Album          string // add uploads to this album
	DeleteFromHost bool   // delete unchanged sources after upload
}

// Stats are the totals of the current burst of uploads.
type Stats struct {
	QueuedFiles, DoneFiles                int
	QueuedBytes, DoneBytes, UploadedBytes int64
	Uploaded, AlreadyInLibrary, Failed    int
}

// retryItem is one file in the retry queue (path keeps its original spelling).
type retryItem struct {
	path     string
	attempts int
}

type request struct {
	path       string
	preChecked bool
	notBefore  time.Time
	firstTry   time.Time
	length     int64
}

type entry struct {
	path       string
	name       string
	uploadPath string
	tempDir    string
	size       int64
	modTime    time.Time
}

type job struct {
	e       *entry
	slot    int
	started time.Time
	phase   atomic.Value // string
	sent    atomic.Int64
	// sampled by the main loop
	lastSent   int64
	lastSample time.Time
	speed      float64
}

type result struct {
	j      *job
	res    uploader.Result
	err    error
	hash   string // SHA-256 of the source, computed on the upload goroutine
	album  string // album key after adding (when an album is set)
	albErr error
}

// Engine runs the watcher.
type Engine struct {
	cfg   Config
	db    *store.Store
	chk   *dedup.Checker
	up    uploader.Uploader
	con   *ui.Console
	probe *media.ReadyProbe

	slots   int
	queue   []*request
	queued  map[string]bool
	flight  map[string]bool
	retry   map[string]*retryItem
	jobs    map[int]*job
	results chan result
	stats   Stats

	phase       string
	startedAt   time.Time
	scanner     *scan.Scanner
	scanActive  bool
	scanDone    chan scan.Summary
	scanOut     chan dedup.Decision
	scanIsSweep bool

	recent     map[string]time.Time
	lastState  time.Time
	lastPanel  time.Time
	lastPlain  time.Time
	albumMu    sync.Mutex
	albumKey   string
	jobCtx     context.Context
	jobsWG     sync.WaitGroup
	StatePath  string
	Now        func() time.Time
	OnIdleHook func() // tests: called after each loop iteration
}

// New prepares an engine. con receives all console output.
func New(cfg Config, db *store.Store, up uploader.Uploader, con *ui.Console) *Engine {
	slots := cfg.Jobs
	if slots < 1 {
		slots = 3
	}
	e := &Engine{
		cfg: cfg, db: db, chk: dedup.NewChecker(db), up: up, con: con,
		probe:     media.NewReadyProbe(),
		slots:     slots,
		queued:    map[string]bool{},
		flight:    map[string]bool{},
		retry:     map[string]*retryItem{},
		jobs:      map[int]*job{},
		results:   make(chan result, slots),
		recent:    map[string]time.Time{},
		phase:     "starting",
		StatePath: state.Path(cfg.Home),
		Now:       time.Now,
	}
	e.scanner = &scan.Scanner{Checker: e.chk, Threads: cfg.ScanThreads}
	return e
}

// key normalises a path for the in-memory sets (case-insensitive on Windows).
func key(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// Log writes to the logs table and prints the line.
func (e *Engine) Log(level, msg string) {
	_ = e.db.Log(level, msg)
	col := ui.Gray
	switch level {
	case "ERROR":
		col = ui.Red
	case "WARN":
		col = ui.Yellow
	case "OK":
		col = ui.Green
	}
	e.con.Println(col, fmt.Sprintf("[%s][%s] %s", time.Now().Format("2006-01-02 15:04:05"), level, msg))
}

// Stats returns the current burst totals (main loop or after Run returns).
func (e *Engine) Stats() Stats { return e.stats }

// Run is the watcher: it returns when ctx ends.
func (e *Engine) Run(ctx context.Context) error {
	jobCtx, cancelJobs := context.WithCancel(context.Background())
	e.jobCtx = jobCtx
	defer func() {
		cancelJobs()
		e.jobsWG.Wait()
		e.drainResults()
		for _, j := range e.jobs {
			e.cleanup(j.e)
		}
		e.con.ClearPanel()
		e.con.Println(ui.Red, "Watcher stopped. Database: "+filepath.Join(e.cfg.Home, "gphotos.db"))
		e.phase = "stopped"
		e.writeState(true)
		e.Log("INFO", "Watcher stopped cleanly.")
	}()

	e.startedAt = e.Now()
	e.loadRetries()
	_ = e.db.PurgeLogs(LogRetention)
	removeStaleTemp()

	// Live watching starts first, so files added during the startup sync are not missed
	roots := scan.Roots(e.cfg.WatchDirs)
	w := watch.Start(ctx, roots, func(level, msg string) { e.Log(level, msg) })

	e.con.Println(ui.Cyan, "[Phase 1] Scanning for unrecorded files...")
	e.con.Println(ui.Gray, fmt.Sprintf("  Scanner threads: %d | Parallel uploads: %d", threads(e.cfg.ScanThreads), e.slots))
	for _, r := range e.retryList() {
		if fileExists(r.path) {
			e.request(r.path, false)
		}
	}
	e.phase = "scanning"
	e.writeState(true)
	e.startScan(ctx, e.cfg.Force, false)

	startup := true
	var lastSweep, lastRetry = e.Now(), e.Now()
	sweepRequested := false
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case d, ok := <-e.scanOut:
			if !ok {
				// The scanner closes its results before it reports done: a closed
				// channel yields zero values (an empty path), so stop selecting it
				e.scanOut = nil
				continue
			}
			e.onScanResult(d)
		case sum := <-e.scanDone:
			e.onScanDone(sum)
			if startup {
				e.Log("INFO", startupScanLine(sum))
				if sum.New == 0 && !e.busy() {
					e.con.Println(ui.Green, "[Phase 1] [OK] Everything backed up - zero new files.")
					startup = false
					e.enterWatching()
				} else {
					e.phase = "syncing"
				}
			}
			lastSweep = e.Now()
		case p := <-w.Events:
			e.onEvent(p)
		case <-w.Overflow:
			sweepRequested = true
		case r := <-e.results:
			e.complete(r)
		case <-tick.C:
		}

		e.fill()
		now := e.Now()

		if startup && e.phase == "syncing" && !e.busy() && !e.scanActive {
			startup = false
			e.con.ClearPanel()
			parts := summaryParts(e.stats)
			e.con.Println(ui.Green, "[Phase 1] [OK] Startup sync complete: "+parts+".")
			_ = e.db.Log("INFO", "Startup sync: "+parts+".")
			e.enterWatching()
		}

		if !startup && now.Sub(lastRetry) >= RetryFlush {
			lastRetry = now
			e.flushRetries()
		}
		if !startup && !e.scanActive {
			due := now.Sub(lastSweep) >= SweepInterval
			if due || (sweepRequested && now.Sub(lastSweep) >= OverflowSweep) {
				sweepRequested = false
				lastSweep = now
				e.phase = "sweeping"
				e.writeState(true)
				e.startScan(ctx, false, true)
			}
		}
		e.render(false)
		e.writeState(false)
		if e.OnIdleHook != nil {
			e.OnIdleHook()
		}
	}
}

func (e *Engine) enterWatching() {
	e.phase = "watching"
	e.writeState(true)
	e.con.Println("", "")
	e.con.Println(ui.Yellow, "[Phase 2] Real-time watcher active.")
	e.con.Println(ui.Gray, "  Waiting for new photos and videos... Press Ctrl+C to stop.")
	e.con.Println("", "")
}

func threads(n int) int {
	if n > 0 {
		return n
	}
	return scan.DefaultThreads()
}

func startupScanLine(s scan.Summary) string {
	line := fmt.Sprintf("Startup scan: %d media file(s) checked in %.1fs (%d hashed), %d new", s.Media, s.Duration.Seconds(), s.Hashed, s.New)
	if s.Failed > 0 {
		line += fmt.Sprintf(", %d skipped after earlier permanent failures", s.Failed)
	}
	return line + "."
}

func summaryParts(st Stats) string {
	parts := []string{fmt.Sprintf("%d uploaded (%s)", st.Uploaded, ui.Bytes(float64(st.UploadedBytes)))}
	if st.AlreadyInLibrary > 0 {
		parts = append(parts, fmt.Sprintf("%d already in your library", st.AlreadyInLibrary))
	}
	if st.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed (see status)", st.Failed))
	}
	if skipped := st.QueuedFiles - st.Uploaded - st.AlreadyInLibrary - st.Failed; skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped (duplicates, moved or still in use)", skipped))
	}
	return strings.Join(parts, ", ")
}

// busy: uploads running or waiting.
func (e *Engine) busy() bool { return len(e.jobs) > 0 || len(e.queue) > 0 }

// ---------------------------------------------------------------------------
// Scanning

func (e *Engine) startScan(ctx context.Context, force, sweep bool) {
	e.scanActive = true
	e.scanIsSweep = sweep
	e.scanOut = make(chan dedup.Decision, 256)
	e.scanDone = make(chan scan.Summary, 1)
	e.scanner.Force = force
	out, done := e.scanOut, e.scanDone
	go func() {
		sum := e.scanner.Run(ctx, e.cfg.WatchDirs, out)
		close(out)
		done <- sum
	}()
}

func (e *Engine) onScanResult(d dedup.Decision) {
	if e.scanIsSweep {
		if e.flight[key(d.Path)] || e.queued[key(d.Path)] {
			return
		}
		e.Log("INFO", "Sweep detected new file: "+d.Name)
	}
	e.request(d.Path, true)
}

func (e *Engine) onScanDone(sum scan.Summary) {
	// Results still buffered in the channel come first (nil: already drained;
	// ranging over a nil channel would block forever)
	if e.scanOut != nil {
		for d := range e.scanOut {
			e.onScanResult(d)
		}
	}
	e.scanActive = false
	e.scanOut = nil
	e.scanDone = nil
	for _, w := range sum.Warnings {
		e.Log("WARN", w)
	}
	if sum.Dropped > 0 {
		e.Log("WARN", fmt.Sprintf("... %d more scan warning(s) suppressed.", sum.Dropped))
	}
	if e.scanIsSweep {
		e.phase = "watching"
	}
}

// ---------------------------------------------------------------------------
// Live events

func (e *Engine) onEvent(p string) {
	fi, err := os.Stat(p)
	if err == nil && fi.IsDir() {
		// A folder added or moved into a watched folder: queue its media files
		if media.IsLink(p) {
			return
		}
		e.walkNewFolder(p)
		return
	}
	if !media.IsMediaName(p) {
		return
	}
	now := e.Now()
	if last, ok := e.recent[key(p)]; ok && now.Sub(last) < Debounce {
		return
	}
	e.recent[key(p)] = now
	if len(e.recent) > 200 {
		for k, t := range e.recent {
			if now.Sub(t) > time.Minute {
				delete(e.recent, k)
			}
		}
	}
	e.request(p, false)
}

func (e *Engine) walkNewFolder(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		e.Log("WARN", "Error scanning added subfolder "+dir+" - "+err.Error())
		return
	}
	for _, en := range entries {
		p := filepath.Join(dir, en.Name())
		if media.MaybeLink(en.Type()) && media.IsLink(p) {
			continue
		}
		if en.IsDir() {
			e.walkNewFolder(p)
			continue
		}
		if media.IsMediaName(p) && !media.InModulesDir(p) {
			e.request(p, false)
		}
	}
}

// ---------------------------------------------------------------------------
// Queue

// request queues path for upload (Request-Upload).
func (e *Engine) request(path string, preChecked bool) {
	k := key(path)
	if e.flight[k] || e.queued[k] {
		return
	}
	e.queued[k] = true
	if !e.busy() {
		e.stats = Stats{} // a new burst after an idle period starts fresh totals
	}
	var length int64
	if fi, err := os.Stat(path); err == nil {
		length = fi.Size()
	}
	e.stats.QueuedFiles++
	e.stats.QueuedBytes += length
	e.queue = append(e.queue, &request{path: path, preChecked: preChecked, length: length})
}

type verdict int

const (
	vDrop  verdict = iota
	vKnown         // already recorded and unchanged: nothing to do, not part of the backlog
	vWait
	vStart
)

// prepare checks a queued file (New-UploadEntry).
func (e *Engine) prepare(r *request) (*entry, verdict) {
	p := r.path
	skip := func(why string) (*entry, verdict) {
		e.Log("INFO", "Skipped "+filepath.Base(p)+": "+why)
		return nil, vDrop
	}
	if media.InModulesDir(p) || !media.IsMediaName(p) {
		return skip("not a supported media file")
	}
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		e.removeRetry(p)
		return skip("no longer exists (moved or deleted)")
	}
	if media.IsLink(p) || media.IsLink(filepath.Dir(p)) {
		return skip("it is a link")
	}
	if e.flight[key(p)] {
		return skip("already being uploaded")
	}
	switch e.probe.Probe(p) {
	case media.NotFound:
		e.removeRetry(p)
		return skip("no longer exists (moved or deleted)")
	case media.Wait:
		now := e.Now()
		if r.firstTry.IsZero() {
			r.firstTry = now
		}
		if now.Sub(r.firstTry) < ReadyTimeout {
			return nil, vWait
		}
		e.probe.Forget(p)
		e.Log("WARN", "File still downloading or locked ("+fi.Name()+") - remaining in queue for completion.")
		e.saveRetry(p, e.attempts(p))
		return nil, vDrop
	}
	fi, err = os.Stat(p)
	if err != nil {
		return nil, vDrop
	}
	if !e.cfg.Force {
		if r.preChecked {
			// A scan result is stale if the file was uploaded since
			if e.chk.RecordedUnchanged(p, fi.Size(), media.Ticks(fi.ModTime())) {
				return nil, vKnown
			}
		} else {
			d, err := e.chk.Check(p, fi.Size(), media.Ticks(fi.ModTime()))
			if err == nil && d.Kind != dedup.New {
				if err := e.chk.Apply(d); err != nil {
					e.Log("WARN", "Could not record "+fi.Name()+": "+err.Error())
				}
				return nil, vKnown
			}
		}
	}
	en := &entry{path: p, name: fi.Name(), uploadPath: p, size: fi.Size(), modTime: fi.ModTime()}
	if media.NeedsJPEGCopy(p) {
		// JFIF is plain JPEG, but Google Photos rejects the extension: upload a .jpg copy
		if err := makeJPEGCopy(en); err != nil {
			e.Log("ERROR", "Could not prepare JPEG copy of "+en.name+": "+err.Error())
			e.cleanup(en)
			return nil, vDrop
		}
	}
	return en, vStart
}

// fill starts queued uploads up to the slot limit (Update-UploadPool).
func (e *Engine) fill() {
	now := e.Now()
	budget := len(e.queue)
	for len(e.jobs) < e.slots && budget > 0 && len(e.queue) > 0 {
		r := e.queue[0]
		e.queue = e.queue[1:]
		budget--
		if r.notBefore.After(now) {
			e.queue = append(e.queue, r)
			continue
		}
		en, v := e.prepare(r)
		if v == vWait {
			// Not ready yet: probe again in 2 s without blocking other uploads
			r.notBefore = now.Add(ReadyRecheck)
			e.queue = append(e.queue, r)
			continue
		}
		delete(e.queued, key(r.path))
		if v == vKnown {
			// e.g. a folder event for a file that is already backed up: not a skipped file
			e.stats.QueuedFiles--
			e.stats.QueuedBytes -= r.length
			continue
		}
		if v == vDrop {
			// Dropped (already uploaded, vanished, still locked...): no longer part of the backlog
			e.stats.DoneFiles++
			e.stats.DoneBytes += r.length
			continue
		}
		// The file may have grown since it was queued (it was still being written)
		e.stats.QueuedBytes += en.size - r.length
		e.start(en)
	}
}

func (e *Engine) freeSlot() int {
	for i := 0; i < e.slots; i++ {
		if e.jobs[i] == nil {
			return i
		}
	}
	return -1
}

func (e *Engine) start(en *entry) {
	slot := e.freeSlot()
	e.flight[key(en.path)] = true
	j := &job{e: en, slot: slot, started: e.Now(), lastSample: e.Now()}
	j.phase.Store(uploader.PhaseChecking)
	e.jobs[slot] = j

	if e.stats.QueuedFiles <= e.slots {
		// During a large backlog the panel shows what is uploading; announce only new files
		e.con.Println(ui.Cyan, fmt.Sprintf("[%s] Detected  : %s (%s)", time.Now().Format("15:04:05"), en.name, ui.Bytes(float64(en.size))))
		e.con.Println(ui.Gray, "             Path      : "+en.path)
	}

	e.jobsWG.Add(1)
	go func() {
		defer e.jobsWG.Done()
		res, err := e.up.Upload(e.jobCtx, slot, en.uploadPath, func(p uploader.Progress) {
			j.phase.Store(p.Phase)
			if p.Phase == uploader.PhaseUploading || p.Phase == uploader.PhaseFinishing {
				j.sent.Store(p.Sent)
			}
		})
		r := result{j: j, res: res, err: err}
		if err == nil {
			// Hash here, not on the main loop: a large video takes seconds
			r.hash, _ = media.HashFile(en.path)
			if e.cfg.Album != "" && res.MediaKey != "" {
				r.album, r.albErr = e.addToAlbum(res.MediaKey)
			}
		}
		e.results <- r
	}()
}

func (e *Engine) addToAlbum(mediaKey string) (string, error) {
	e.albumMu.Lock()
	defer e.albumMu.Unlock()
	target := e.albumKey
	if target == "" {
		target = e.cfg.Album
		if k, ok := e.db.AlbumKey(e.cfg.Album); ok {
			target = k
		}
	}
	k, err := e.up.AddToAlbum(e.jobCtx, []string{mediaKey}, target)
	if err != nil {
		return "", err
	}
	if e.albumKey == "" && k != "" {
		e.albumKey = k
		_ = e.db.SaveAlbumKey(e.cfg.Album, k)
	}
	return k, nil
}

func (e *Engine) drainResults() {
	for {
		select {
		case r := <-e.results:
			delete(e.jobs, r.j.slot)
			delete(e.flight, key(r.j.e.path))
			e.cleanup(r.j.e)
		default:
			return
		}
	}
}

// complete records a finished upload (Complete-UploadJob).
func (e *Engine) complete(r result) {
	j, en := r.j, r.j.e
	delete(e.jobs, j.slot)
	defer func() {
		delete(e.flight, key(en.path))
		e.cleanup(en)
	}()
	if r.err != nil && e.jobCtx.Err() != nil {
		return // shutting down
	}
	elapsed := e.Now().Sub(j.started).Seconds()
	e.stats.DoneFiles++
	e.stats.DoneBytes += en.size

	if r.err == nil {
		if r.res.AlreadyInLibrary {
			e.stats.AlreadyInLibrary++
			e.Log("OK", fmt.Sprintf("ALREADY IN LIBRARY | %s (%s) - recorded, nothing sent", en.name, ui.Bytes(float64(en.size))))
		} else {
			e.stats.Uploaded++
			e.stats.UploadedBytes += en.size
			speed := ""
			if elapsed > 0 && en.size > 0 {
				speed = ", " + ui.Bytes(float64(en.size)/elapsed) + "/s"
			}
			e.Log("OK", fmt.Sprintf("SUCCESS | %s (%s in %.1fs%s)", en.name, ui.Bytes(float64(en.size)), elapsed, speed))
		}
		if r.albErr != nil {
			e.Log("WARN", "Could not add "+en.name+" to album "+e.cfg.Album+": "+redact.Error(r.albErr))
		}
		fi, statErr := os.Stat(en.path)
		changed := statErr == nil && (fi.Size() != en.size || !fi.ModTime().Equal(en.modTime))
		if e.cfg.DeleteFromHost && changed {
			e.Log("WARN", "Source changed during upload; keeping local file and queueing it again: "+en.name)
			e.saveRetry(en.path, 0)
			return
		}
		err := e.db.SaveUpload(store.Upload{
			Path: en.path, MediaKey: r.res.MediaKey, FileName: en.name, Size: en.size,
			Hash: r.hash, Ticks: media.Ticks(en.modTime),
		})
		if err != nil {
			e.Log("ERROR", "Failed to persist upload record for "+en.name+" to database: "+err.Error())
			e.saveRetry(en.path, 0)
			return
		}
		delete(e.retry, key(en.path))
		if e.cfg.DeleteFromHost {
			e.removeSource(en)
		}
		return
	}

	e.stats.Failed++
	if reason, ok := uploader.IsPermanent(r.err); ok {
		// Refused: retrying will not help until the file changes
		e.Log("WARN", "SKIPPED by gotohp: "+en.name+" ("+reason+") - not retried unless the file changes")
		e.saveFailed(en, redact.String(reason))
		return
	}
	errText := redact.Error(r.err)
	e.Log("WARN", "Upload error for "+en.name+": "+errText)
	attempts := e.attempts(en.path) + 1
	if attempts >= MaxRetry {
		e.Log("ERROR", fmt.Sprintf("GAVE UP after %d upload attempts: %s - not retried unless the file changes", attempts, en.name))
		e.saveFailed(en, errText)
		return
	}
	e.Log("WARN", fmt.Sprintf("FAILED upload (attempt %d/%d) - queued for retry: %s", attempts, MaxRetry, en.name))
	e.saveRetry(en.path, attempts)
}

// removeSource deletes an uploaded file, only if it is unchanged since the upload.
func (e *Engine) removeSource(en *entry) {
	fi, err := os.Stat(en.path)
	if err != nil {
		return
	}
	if fi.Size() != en.size || !fi.ModTime().Equal(en.modTime) {
		e.Log("WARN", "Source changed during upload; keeping local file: "+en.name)
		return
	}
	if err := os.Remove(en.path); err != nil {
		e.Log("ERROR", "Failed to delete uploaded source "+en.path+": "+err.Error())
		return
	}
	e.Log("OK", "Deleted source after successful upload: "+en.name)
}

func (e *Engine) saveFailed(en *entry, reason string) {
	if err := e.db.SaveFailed(en.path, en.size, media.Ticks(en.modTime), reason); err != nil {
		e.Log("ERROR", "Could not record failure of "+en.name+": "+err.Error())
	}
	delete(e.retry, key(en.path))
}

func (e *Engine) saveRetry(path string, attempts int) {
	_ = e.db.SaveRetry(path, attempts)
	e.retry[key(path)] = &retryItem{path: path, attempts: attempts}
}

func (e *Engine) attempts(path string) int {
	if r := e.retry[key(path)]; r != nil {
		return r.attempts
	}
	return 0
}

func (e *Engine) removeRetry(path string) {
	if _, ok := e.retry[key(path)]; ok {
		_ = e.db.RemoveRetry(path)
		delete(e.retry, key(path))
	}
}

func (e *Engine) retryList() []*retryItem {
	out := make([]*retryItem, 0, len(e.retry))
	for _, r := range e.retry {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// loadRetries reads the retry queue, dropping files uploaded meanwhile.
func (e *Engine) loadRetries() {
	rows, err := e.db.Retries()
	if err != nil {
		return
	}
	for _, r := range rows {
		if !e.db.HasPath(r.Path) {
			e.retry[key(r.Path)] = &retryItem{path: r.Path, attempts: r.Attempts}
		}
	}
	if len(e.retry) > 0 {
		e.Log("WARN", fmt.Sprintf("Retry queue: %d file(s) pending.", len(e.retry)))
	}
}

// flushRetries requeues files from the retry queue (every 30 s).
func (e *Engine) flushRetries() {
	for _, r := range e.retryList() {
		if e.db.HasPath(r.path) || !fileExists(r.path) {
			e.removeRetry(r.path)
			continue
		}
		if !e.flight[key(r.path)] {
			e.request(r.path, false)
		}
	}
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// ---------------------------------------------------------------------------
// Temporary .jpg copies

const tempPrefix = "GoogleUnlimited_"

func makeJPEGCopy(en *entry) error {
	dir, err := os.MkdirTemp("", tempPrefix+"*")
	if err != nil {
		return err
	}
	en.tempDir = dir
	dst := filepath.Join(dir, strings.TrimSuffix(en.name, filepath.Ext(en.name))+".jpg")
	in, err := os.Open(en.path)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = os.Chtimes(dst, en.modTime, en.modTime)
	en.uploadPath = dst
	return nil
}

func (e *Engine) cleanup(en *entry) {
	if en.tempDir != "" {
		_ = os.RemoveAll(en.tempDir)
		en.tempDir = ""
	}
}

// removeStaleTemp deletes .jpg copies left by uploads that were killed (older
// than 6 h, so a copy in use by another installation is never touched).
func removeStaleTemp() {
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), tempPrefix+"*"))
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil && fi.IsDir() && time.Since(fi.ModTime()) > StaleTempAfter {
			_ = os.RemoveAll(m)
		}
	}
}
