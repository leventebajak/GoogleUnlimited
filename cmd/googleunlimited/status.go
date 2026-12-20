package main

import (
	"flag"
	"fmt"
	"path/filepath"

	"googleunlimited/internal/instance"
	"googleunlimited/internal/state"
	"googleunlimited/internal/store"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

const rule = "=========================================================="

func (c *cli) cmdStatus() error {
	con := c.con
	con.Println("", "")
	con.Println(ui.Cyan, rule)
	con.Println(ui.Green, "  *  Google Photos Sync Status")
	con.Println(ui.Gray, "  Database: "+c.paths.DB)
	con.Println(ui.Cyan, rule)

	if testUploader() == nil {
		if err := uploader.LoadAccounts(c.paths.Config); err == nil {
			if _, sel := uploader.Accounts(); sel != "" {
				con.Println(ui.Green, "  Active Account       : "+sel)
			} else {
				con.Println(ui.Yellow, "  Active Account       : none (run: googleunlimited creds add)")
			}
		}
	}
	if pid := instance.Running(c.paths.Lock); pid != 0 {
		con.Println(ui.Green, "  Watcher Service State: RUNNING (Active in Background)")
		c.showLiveState()
	} else {
		con.Println(ui.Gray, "  Watcher Service State: STOPPED (Not running)")
	}
	con.Println("", "")

	db, err := store.OpenReadOnly(c.paths.DB)
	if err != nil {
		con.Println(ui.Gray, "  No upload history yet ("+filepath.Base(c.paths.DB)+" not found).")
		con.Println(ui.Cyan, rule)
		return nil
	}
	defer db.Close()
	total, _ := db.CountUploads()
	retries, _ := db.Retries()
	failed, _ := db.FailedList()
	con.Println(ui.Yellow, fmt.Sprintf("  Total Uploaded Files : %d", total))
	col := ui.Green
	if len(retries) > 0 {
		col = ui.Red
	}
	con.Println(col, fmt.Sprintf("  Pending Retries      : %d", len(retries)))
	col = ui.Green
	if len(failed) > 0 {
		col = ui.Yellow
	}
	con.Println(col, fmt.Sprintf("  Failed (not retried) : %d", len(failed)))

	if recent, _ := db.RecentUploads(10); len(recent) > 0 {
		con.Println("", "")
		con.Println(ui.Cyan, "  Last 10 Uploads:")
		for _, u := range recent {
			con.Println(ui.Gray, fmt.Sprintf("    [%s] %s", u.UploadedAt, baseName(u.Path)))
		}
	}
	if len(failed) > 0 {
		con.Println("", "")
		con.Println(ui.Yellow, "  Failed Files (retried automatically once the file changes):")
		for i, f := range failed {
			if i == 20 {
				con.Println(ui.Yellow, fmt.Sprintf("    ... and %d more", len(failed)-20))
				break
			}
			con.Println(ui.Yellow, fmt.Sprintf("    [%s] %s - %s", f.FailedAt, baseName(f.Path), f.Reason))
		}
	}
	if len(retries) > 0 {
		con.Println("", "")
		con.Println(ui.Yellow, "  Pending Retries in Queue:")
		for _, r := range retries {
			con.Println(ui.Yellow, fmt.Sprintf("    %s (attempt %d)", r.Path, r.Attempts))
		}
	}
	con.Println(ui.Cyan, rule)
	return nil
}

// baseName works for paths written on either OS (dual boot).
func baseName(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' || p[i] == '\\' {
			return p[i+1:]
		}
	}
	return p
}

func (c *cli) showLiveState() {
	con := c.con
	st, err := state.Read(c.paths.State)
	if err != nil {
		con.Println(ui.Gray, "  Live activity        : not available yet")
		return
	}
	phase := map[string]string{
		"scanning": "scanning watched folders",
		"syncing":  "uploading the startup backlog",
		"sweeping": "running the safety sweep",
		"watching": "watching for new files",
	}[st.Phase]
	if phase == "" {
		phase = st.Phase
	}
	con.Println(ui.Cyan, "  Live activity        : "+phase)
	if age := int(st.Age().Seconds()); age > 30 {
		con.Println(ui.Yellow, fmt.Sprintf("                         (last update %ds ago - the watcher may be busy or stuck)", age))
	}
	if st.Scan.Active {
		con.Println(ui.Gray, fmt.Sprintf("  Scan progress        : %d files checked, %d new so far", st.Scan.Checked, st.Scan.New))
	}
	b := st.Backlog
	if b.Active {
		all := b.QueuedBytes
		if b.DoneBytes > all {
			all = b.DoneBytes
		}
		line := fmt.Sprintf("%d of %d files, %s of %s", b.DoneFiles, b.QueuedFiles, ui.Bytes(float64(b.DoneBytes)), ui.Bytes(float64(all)))
		if b.ETASeconds != nil {
			line += ", " + ui.Remaining(float64(*b.ETASeconds))
		}
		if b.Waiting > 0 {
			line += fmt.Sprintf(", %d waiting", b.Waiting)
		}
		con.Println(ui.Gray, "  Upload progress      : "+line)
		for _, u := range st.Uploads {
			var detail string
			switch u.Phase {
			case uploader.PhaseChecking:
				detail = "checking library"
			case uploader.PhaseFinishing:
				detail = "finishing"
			default:
				pct := 0
				if u.TotalBytes > 0 {
					pct = int(100 * u.SentBytes / u.TotalBytes)
				}
				detail = fmt.Sprintf("%d%%, %s of %s", pct, ui.Bytes(float64(u.SentBytes)), ui.Bytes(float64(u.TotalBytes)))
				if u.SpeedBps > 1024 {
					detail += ", " + ui.Bytes(float64(u.SpeedBps)) + "/s"
				}
			}
			con.Println(ui.Gray, "    -> "+u.Name+": "+detail)
		}
	}
	if b.Uploaded > 0 || b.AlreadyInLibrary > 0 || b.Failed > 0 {
		con.Println(ui.Gray, fmt.Sprintf("  This run so far      : %d uploaded, %d already in library, %d failed", b.Uploaded, b.AlreadyInLibrary, b.Failed))
	}
}

func (c *cli) cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	n := fs.Int("n", 30, "entries")
	if err := fs.Parse(args); err != nil {
		return errExit(2)
	}
	con := c.con
	con.Println("", "")
	con.Println(ui.Cyan, rule)
	con.Println(ui.Green, fmt.Sprintf("  *  Google Photos Sync - Activity Logs (Last %d)", *n))
	con.Println(ui.Gray, "  Database: "+c.paths.DB)
	con.Println(ui.Cyan, rule)
	db, err := store.OpenReadOnly(c.paths.DB)
	var rows []store.LogRow
	if err == nil {
		rows, _ = db.RecentLogs(*n)
		db.Close()
	}
	if len(rows) == 0 {
		con.Println(ui.Gray, "  No activity logs found.")
	}
	for _, l := range rows {
		col := ui.Gray
		switch l.Level {
		case "ERROR":
			col = ui.Red
		case "WARN":
			col = ui.Yellow
		case "OK":
			col = ui.Green
		}
		con.Println(col, fmt.Sprintf("[%s][%s] %s", l.Timestamp, l.Level, l.Message))
	}
	con.Println(ui.Cyan, rule)
	return nil
}
