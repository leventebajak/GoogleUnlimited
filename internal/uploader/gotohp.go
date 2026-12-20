package uploader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"

	"googleunlimited/third_party/gotohp/core"
)

// Gotohp uploads through gotohp's library with the same options its CLI uses by
// default (gotohp's own device profile and endpoints, nothing added).
type Gotohp struct {
	opts core.UploadOptions

	mu   sync.Mutex
	apis map[int]*core.Api
}

// LoadAccounts loads gotohp.config from path.
func LoadAccounts(configPath string) error { return core.LoadConfig(configPath) }

// Accounts lists the e-mail addresses in the loaded config and the selected one.
func Accounts() (emails []string, selected string) {
	cfg := (&core.ConfigManager{}).GetConfig()
	for _, c := range cfg.Account.Credentials {
		v, err := url.ParseQuery(c)
		if err != nil || v.Get("Email") == "" {
			continue
		}
		emails = append(emails, v.Get("Email"))
	}
	return emails, cfg.Account.Selected
}

// SelectAccount makes email (or the unique account containing it) the active one.
func SelectAccount(query string) (string, error) {
	emails, _ := Accounts()
	var match []string
	for _, e := range emails {
		if strings.EqualFold(e, query) {
			match = []string{e}
			break
		}
		if strings.Contains(strings.ToLower(e), strings.ToLower(query)) {
			match = append(match, e)
		}
	}
	switch len(match) {
	case 0:
		return "", fmt.Errorf("no account matches %q", query)
	case 1:
		(&core.ConfigManager{}).SetSelected(match[0])
		return match[0], nil
	default:
		return "", fmt.Errorf("%q matches several accounts: %s", query, strings.Join(match, ", "))
	}
}

// AddAccount adds an account from an Embedded Setup oauth_token cookie (exchanged
// with Google and validated) or from a raw credential string, and selects it.
func AddAccount(value string) (string, error) {
	cm := &core.ConfigManager{}
	value = strings.TrimSpace(value)
	if core.LooksLikeAuthString(value) {
		if err := cm.AddCredentials(value); err != nil {
			return "", err
		}
		v, _ := url.ParseQuery(value)
		return v.Get("Email"), nil
	}
	return cm.AddGoogleAccountWithProxy(value, "")
}

// RemoveAccount removes the account with this e-mail address.
func RemoveAccount(email string) error { return (&core.ConfigManager{}).RemoveCredentials(email) }

// NewGotohp returns an uploader for account ("" = the selected one). force
// uploads even files Google already has; p supplies the saved preferences.
func NewGotohp(account string, force bool, p Prefs) *Gotohp {
	opts := core.DefaultPreferences.UploadOptions()
	opts.Api.Account = account
	opts.ForceUpload = force
	opts.SetDateFromFilename = p.SetDateFromFilename
	opts.DeleteFromHost = false // the watcher deletes, and only unchanged files
	opts.Threads = 1
	return &Gotohp{opts: opts, apis: map[int]*core.Api{}}
}

func (g *Gotohp) api(worker int) (*core.Api, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if a := g.apis[worker]; a != nil {
		return a, nil
	}
	a, err := core.NewApi(g.opts.Api)
	if err != nil {
		return nil, err
	}
	g.apis[worker] = a
	return a, nil
}

func (g *Gotohp) drop(worker int) {
	g.mu.Lock()
	delete(g.apis, worker)
	g.mu.Unlock()
}

// Upload sends one file. Files gotohp would not accept (formats Google Photos
// does not take) fail with a PermanentError without contacting Google.
func (g *Gotohp) Upload(ctx context.Context, worker int, path string, onProgress func(Progress)) (Result, error) {
	ok, err := core.FilterGooglePhotosFiles([]string{path}, g.opts)
	if err != nil {
		return Result{}, err
	}
	if len(ok) == 0 {
		return Result{}, &PermanentError{Reason: "file type not accepted by Google Photos"}
	}
	api, err := g.api(worker)
	if err != nil {
		return Result{}, err
	}
	rep := &reporter{onProgress: onProgress}
	key, err := core.UploadFile(ctx, api, path, g.opts, worker, rep)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return Result{}, ctx.Err()
		}
		// A failed client may hold a stale token: sign in afresh next time
		g.drop(worker)
		return Result{}, err
	}
	return Result{MediaKey: key, AlreadyInLibrary: rep.already}, nil
}

// AddToAlbum adds media keys to an album by name (creating it) or by key.
func (g *Gotohp) AddToAlbum(ctx context.Context, mediaKeys []string, albumNameOrKey string) (string, error) {
	api, err := core.NewApi(g.opts.Api)
	if err != nil {
		return "", err
	}
	cancel := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { close(cancel) })
	defer stop()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	keys, err := core.NewAlbumManager(api, core.NopReporter{}, logger, cancel).AddToAlbum(mediaKeys, albumNameOrKey)
	if err != nil {
		return "", err
	}
	if len(keys) == 0 {
		return albumNameOrKey, nil
	}
	return keys[len(keys)-1], nil
}

// reporter turns gotohp's per-stage status into Progress.
type reporter struct {
	core.NopReporter
	onProgress func(Progress)
	already    bool
}

func (r *reporter) ThreadStatus(s core.ThreadStatus) {
	p := Progress{Sent: s.BytesUploaded, Total: s.BytesTotal}
	switch s.Status {
	case "hashing", "checking":
		p.Phase = PhaseChecking
	case "uploading":
		p.Phase = PhaseUploading
	case "finalizing":
		p.Phase = PhaseFinishing
	case "completed":
		if s.Message == "Already in library" {
			r.already = true
		}
		return
	default:
		return
	}
	if r.onProgress != nil {
		r.onProgress(p)
	}
}
