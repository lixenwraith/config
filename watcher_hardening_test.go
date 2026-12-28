package config

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func manualWatcher(t *testing.T, c *Config, path string) *watcher {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &watcher{ctx: ctx, cancel: cancel, opts: WatchOptions{ReloadTimeout: time.Second, MaxWatchers: 10}, path: path, watchers: make(map[int64]chan string), read: FileStore.read}
	w.watching.Store(true)
	c.mutex.Lock()
	c.watcher = w
	c.mutex.Unlock()
	t.Cleanup(c.StopAutoUpdate)
	return w
}

func watcherFixture(t *testing.T) (*Config, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("value=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := New()
	if err := c.Register("value", uint8(0)); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	return c, path
}

// A read cannot publish, nor be reported, once the watcher stopped, its timeout
// passed, or the program's own load applied or refused the file meanwhile
func TestReloadCannotPublishAfterStopTimeoutOrNewLoad(t *testing.T) {
	for _, mode := range []string{"stop", "timeout", "new-load", "refused-load", "reset"} {
		t.Run(mode, func(t *testing.T) {
			c, path := watcherFixture(t)
			w := manualWatcher(t, c, path)
			ch := w.subscribe(1)
			text := "value=2\n"
			if mode == "refused-load" {
				text = "value=256\n"
			}
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			staged, err := FileStore{Path: path}.read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			w.read = func(_ FileStore, ctx context.Context) (*fileSnapshot, error) {
				switch mode {
				case "stop":
					c.StopAutoUpdate()
				case "timeout":
					<-ctx.Done()
				case "new-load":
					if err := os.WriteFile(path, []byte("value=3\n"), 0600); err != nil {
						t.Fatal(err)
					}
					if err := c.LoadFile(path); err != nil {
						t.Fatal(err)
					}
				case "refused-load":
					if err := c.LoadFile(path); err == nil {
						t.Fatal("loaded a value past its type")
					}
				case "reset":
					if err := c.ResetSource(SourceFile); err != nil {
						t.Fatal(err)
					}
				}
				return staged, nil // Deliberately complete a stale read successfully.
			}
			if mode == "timeout" {
				w.opts.ReloadTimeout = time.Millisecond
			}
			w.checkAndReload(c)
			want := any(int64(1))
			switch mode {
			case "new-load":
				want = int64(3)
			case "reset":
				want = uint8(0)
			}
			if value, _ := c.Get("value"); value != want {
				t.Fatalf("stale publication: %v want %v", value, want)
			}
			if mode == "timeout" {
				select {
				case event := <-ch:
					if event != EventReloadTimeout {
						t.Fatal(event)
					}
				default:
					t.Fatal("timeout event missing")
				}
			}
			if mode == "stop" {
				if _, ok := <-ch; ok {
					t.Fatal("subscriber not closed by stop")
				}
			}
			if len(ch) != 0 {
				t.Fatalf("a stale read was reported: %s", <-ch)
			}
		})
	}
}

func TestWatcherDebouncesErrorsAndRecovers(t *testing.T) {
	c, path := watcherFixture(t)
	w := manualWatcher(t, c, path)
	w.opts.Debounce = time.Hour
	ch := w.subscribe(1)
	if err := os.WriteFile(path, []byte("value="), 0600); err != nil {
		t.Fatal(err)
	}
	w.checkAndReload(c)
	select {
	case event := <-ch:
		t.Fatalf("transient error emitted: %s", event)
	default:
	}
	if err := os.WriteFile(path, []byte("value=2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w.checkAndReload(c)
	w.observedAt = time.Now().Add(-2 * time.Hour)
	w.checkAndReload(c)
	if value, _ := c.Get("value"); value != int64(2) {
		t.Fatal(value)
	}
	if event := <-ch; event != "value" {
		t.Fatal(event)
	}
	// A stable invalid edit is reported once, worded as LoadFile words it, and
	// leaves the old value intact.
	writeTestFile(t, path, []byte("value=256\n"), 0600)
	w.checkAndReload(c)
	w.observedAt = time.Now().Add(-2 * time.Hour)
	w.checkAndReload(c)
	w.checkAndReload(c)
	select {
	case event := <-ch:
		if want := EventReloadError + ":" + fmt.Sprint(c.LoadFile(path)); event != want {
			t.Fatalf("invalid edit event %q, want %q", event, want)
		}
	default:
		t.Fatal("missing invalid edit event")
	}
	select {
	case event := <-ch:
		t.Fatalf("duplicate invalid edit: %s", event)
	default:
	}
	if value, _ := c.Get("value"); value != int64(2) {
		t.Fatal("invalid value published")
	}
}

func TestWatcherRetriesTimedOutUnchangedContent(t *testing.T) {
	for _, mode := range []string{"read-error", "late-result"} {
		t.Run(mode, func(t *testing.T) {
			c, path := watcherFixture(t)
			w := manualWatcher(t, c, path)
			w.opts.ReloadTimeout = 20 * time.Millisecond
			ch := w.subscribe(1)
			if err := os.WriteFile(path, []byte("value=2\n"), 0600); err != nil {
				t.Fatal(err)
			}
			staged, err := FileStore{Path: path}.read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			attempts := 0
			w.read = func(_ FileStore, ctx context.Context) (*fileSnapshot, error) {
				attempts++
				if attempts <= 2 {
					<-ctx.Done()
					if mode == "read-error" {
						return nil, ctx.Err()
					}
				}
				return staged, nil
			}
			w.checkAndReload(c)
			select {
			case event := <-ch:
				if event != EventReloadTimeout {
					t.Fatal(event)
				}
			default:
				t.Fatal("timeout event missing")
			}
			w.checkAndReload(c)
			if value, _ := c.Get("value"); value != int64(1) {
				t.Fatal("timed-out result published")
			}
			select {
			case event := <-ch:
				t.Fatalf("duplicate timeout: %s", event)
			default:
			}
			w.checkAndReload(c)
			if value, _ := c.Get("value"); value != int64(2) {
				t.Fatal("unchanged content was not retried after timeout")
			}
			select {
			case event := <-ch:
				if event != "value" {
					t.Fatal(event)
				}
			default:
				t.Fatal("recovery event missing")
			}
		})
	}
}

func TestWatcherSameMetadataReplacementAndRecreation(t *testing.T) {
	c, path := watcherFixture(t)
	w := manualWatcher(t, c, path)
	ch := w.subscribe(1)
	w.checkAndReload(c)
	info, _ := os.Stat(path)
	replacement := path + ".new"
	writeTestFile(t, replacement, []byte("value=2\n"), 0600)
	_ = os.Chtimes(replacement, info.ModTime(), info.ModTime())
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	w.checkAndReload(c)
	if value, _ := c.Get("value"); value != int64(2) {
		t.Fatal("replacement missed")
	}
	if event := <-ch; event != "value" {
		t.Fatal(event)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	w.checkAndReload(c)
	w.checkAndReload(c)
	if event := <-ch; event != EventFileDeleted {
		t.Fatal(event)
	}
	select {
	case event := <-ch:
		t.Fatalf("repeated deletion: %s", event)
	default:
	}
	writeTestFile(t, path, []byte("value=3\n"), 0600)
	w.checkAndReload(c)
	if value, _ := c.Get("value"); value != int64(3) {
		t.Fatal("recreation missed")
	}
	c.StopAutoUpdate()
	for range ch {
	} // Stop closes every subscriber synchronously.
	c.AutoUpdateWithOptions(WatchOptions{PollInterval: time.Hour})
	if !c.IsWatching() {
		t.Fatal("restart failed")
	}
}

// A reload cannot publish once the watcher stopped or its timeout passed while
// the validators ran: neither waits for them. Refused after a stop, it is not
// taken as judged: the next watcher judges the file again.
func TestReloadCannotPublishAfterItsValidatorsOutlastIt(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	for _, mode := range []string{"stop", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "c.toml")
			writeTestFile(t, path, []byte("value = 1\n"), 0600)
			var during func()
			c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).
				WithValidator(func(c *Config) error {
					if during != nil {
						during()
					}
					if value, _ := c.Get("value"); mode == "stop" && value == int64(2) {
						return errors.New("value: not 2")
					}
					return nil
				}).Build()
			mustNoError(t, err)
			w := manualWatcher(t, c, path)
			w.opts.ReloadTimeout = 20 * time.Millisecond
			ch := w.subscribe(1)
			writeTestFile(t, path, []byte("value = 2\n"), 0600)
			during = c.StopAutoUpdate
			if mode == "timeout" {
				during = func() { time.Sleep(2 * w.opts.ReloadTimeout) }
			}
			w.checkAndReload(c)
			if value, _ := c.Get("value"); value != int64(1) {
				t.Fatalf("published value %v", value)
			}
			select {
			case event, open := <-ch:
				if open != (mode == "timeout") || open && event != EventReloadTimeout {
					t.Fatalf("event %q, channel open %v", event, open)
				}
			default:
				t.Fatal("neither an event nor a closed channel")
			}
			if during = nil; mode == "stop" {
				w := manualWatcher(t, c, path)
				if events := polled(c, w, w.subscribe(1)); !slices.Equal(events, []string{EventReloadError + ":value: not 2"}) {
					t.Fatalf("the next watcher: events %q", events)
				}
			}
		})
	}
}

// A reload the validators refuse is reported once as reload_error, one line with
// the validator's lines joined, and the prior state stays; the next edit applies
func TestWatcherReportsARefusedReloadOnce(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).
		WithValidator(func(c *Config) error {
			if value, _ := c.Get("value"); value == int64(2) {
				return errors.Join(errors.New("value: not 2"), errors.New("value: really\r\nnot\rever\vat\fall\u0085by\x1cany\x1dmeans\x1eat\u2028all\u2029times"))
			}
			return nil
		}).Build()
	mustNoError(t, err)
	w := manualWatcher(t, c, path)
	ch := w.subscribe(1)
	for _, step := range []struct {
		text, event string
		value       int64
	}{
		{"value = 2\n", EventReloadError + ":value: not 2; value: really; not; ever; at; all; by; any; means; at; all; times", 1},
		{"value = 3\n", "value", 3},
	} {
		writeTestFile(t, path, []byte(step.text), 0600)
		w.checkAndReload(c)
		w.checkAndReload(c)
		if len(ch) != 1 {
			t.Fatalf("%q: %d events, want %q alone", step.text, len(ch), step.event)
		}
		if event := <-ch; event != step.event {
			t.Fatalf("%q: event %q, want %q", step.text, event, step.event)
		}
		if value, _ := c.Get("value"); value != step.value {
			t.Fatalf("%q: value = %v, want %d", step.text, value, step.value)
		}
	}
}

// polled runs two polls, the second to show nothing is sent twice, and returns
// the events they sent
func polled(c *Config, w *watcher, ch <-chan string) []string {
	w.checkAndReload(c)
	w.checkAndReload(c)
	var events []string
	for len(ch) > 0 {
		events = append(events, <-ch)
	}
	return events
}

// A mode change is reported once, and the version that came with it applies in
// the same pass, its own event after the mode's
func TestWatcherAppliesAnEditThatComesWithAModeChange(t *testing.T) {
	c, path := watcherFixture(t)
	w := manualWatcher(t, c, path)
	w.opts.VerifyPermissions = true
	ch := w.subscribe(1)
	for i, step := range []struct {
		text   string
		mode   os.FileMode
		events []string
		value  int64
	}{
		{"value=2\n", 0600, []string{"value"}, 2},
		{"value=2\n", 0640, []string{EventPermissionsChanged}, 2},
		{"value=3\n", 0600, []string{EventPermissionsChanged, "value"}, 3},
		{"value=3\n", 0600, nil, 3},
		{"value=3\n", 0000, nil, 3}, // a mode all the same, which root alone reads past
		{"value=3\n", 0644, []string{EventPermissionsChanged}, 3},
	} {
		if step.mode == 0 && os.Geteuid() != 0 {
			break
		}
		writeTestFile(t, path, []byte(step.text), 0600)
		mustNoError(t, os.Chmod(path, step.mode))
		if events := polled(c, w, ch); !slices.Equal(events, step.events) {
			t.Fatalf("step %d: events %q, want %q", i, events, step.events)
		}
		if value, _ := c.Get("value"); value != step.value {
			t.Fatalf("step %d: value %v, want %d", i, value, step.value)
		}
	}
}

// The watcher applies no bytes again that a load judged: the file as it was
// loaded, when the watcher starts and when the program loads it again, and a
// file LoadFile refused, even during the watcher's read, which is not reported
// again either
func TestWatcherLeavesWhatALoadJudged(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).
		WithSecurityOptions(SecurityOptions{MaxFileSize: 64}).
		WithValidator(func(c *Config) error {
			if value, _ := c.Get("value"); value == int64(9) {
				return errors.New("value: not 9")
			}
			return nil
		}).Build()
	mustNoError(t, err)
	mustNoError(t, c.SetSource(SourceFile, "value", int64(5)))
	w := manualWatcher(t, c, path)
	ch := w.subscribe(1)
	left := func(what string, value int64) {
		t.Helper()
		version := c.version.Load()
		if events := polled(c, w, ch); events != nil || c.version.Load() != version || w.handled != w.observed {
			t.Fatalf("%s: events %q, %d publications, handled %v", what, events, c.version.Load()-version, w.handled == w.observed)
		}
		if held, _ := c.GetSource("value", SourceFile); held != value {
			t.Fatalf("%s: the file source holds %v, want %d", what, held, value)
		}
	}
	left("the file as loaded", 5)
	writeTestFile(t, path, []byte("value = 2\n"), 0600)
	mustNoError(t, c.LoadFile(path))
	left("the program's own load", 2)
	writeTestFile(t, path, []byte("value = 9\n"), 0600)
	if err := c.LoadFile(path); !errors.Is(err, ErrValidation) {
		t.Fatalf("LoadFile of a refused file: %v", err)
	}
	left("a file LoadFile refused", 2)
	writeTestFile(t, path, []byte("value=9\n"), 0600)
	w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
		w.read = FileStore.read
		if err := c.LoadFile(path); !errors.Is(err, ErrValidation) {
			t.Errorf("LoadFile during the read: %v", err)
		}
		return file.read(ctx)
	}
	left("a file LoadFile refused during the watcher's read", 2)
	// The same bytes are a new edit when they come back after another version,
	// refused, applied or too large to read, or after the file went
	for _, step := range []struct{ text, event string }{
		{"value = \n", EventReloadError + `:config file "` + path + `": failed to parse TOML: `},
		{"value = 9\n", EventReloadError + ":value: not 9"},
		{"value = 3\n", "value"},
		{"value = 9\n", EventReloadError + ":value: not 9"},
		{"value = 3\n", ""},
		{"value = 9\n", EventReloadError + ":value: not 9"},
		{"", EventFileDeleted},
		{"value = 9\n", EventReloadError + ":value: not 9"},
		{"# " + strings.Repeat("-", 64) + "\n", EventReloadError + `:config file "` + path + `": exceeds maximum size 64`},
		{"value = 9\n", EventReloadError + ":value: not 9"},
	} {
		if step.text == "" {
			mustNoError(t, os.Remove(path))
		} else {
			writeTestFile(t, path, []byte(step.text), 0600)
		}
		if events := polled(c, w, ch); len(events) != min(len(step.event), 1) || step.event != "" && !strings.HasPrefix(events[0], step.event) {
			t.Fatalf("%q: events %q, want %q", step.text, events, step.event)
		}
	}
}

// loadingStore holds data, and loads the file at path into c as it gives it
type loadingStore struct {
	c    *Config
	path string
	data []byte
}

func (s loadingStore) Load() ([]byte, error) { return s.data, s.c.LoadFile(s.path) }
func (s loadingStore) Store([]byte) error    { return nil }

// A refusal a load outdated, committing since its bytes were read, is told all
// the same and not noted, so the watcher judges those bytes when it next reads
// them: a load's own refusal, and the watcher's
func TestARefusalALoadOutdatedIsToldButNotNoted(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).
		WithValidator(func(c *Config) error {
			if value, _ := c.Get("value"); value == int64(9) {
				return errors.New("value: not 9")
			}
			return nil
		}).Build()
	mustNoError(t, err)
	w := manualWatcher(t, c, path)
	ch := w.subscribe(1)
	if err := c.LoadStore(loadingStore{c, path, []byte("value = 9\n")}); !errors.Is(err, ErrValidation) {
		t.Fatalf("LoadStore: %v", err)
	}
	writeTestFile(t, path, []byte("value = 9\n"), 0600)
	if events := polled(c, w, ch); !slices.Equal(events, []string{EventReloadError + ":value: not 9"}) {
		t.Errorf("bytes a load refused after another load: events %q", events)
	}
	writeTestFile(t, path, []byte("value = \n"), 0600)
	w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
		w.read = FileStore.read
		snapshot, err := file.read(ctx)
		writeTestFile(t, path, []byte("value = 2\n"), 0600)
		mustNoError(t, c.LoadFile(path))
		writeTestFile(t, path, []byte("value = \n"), 0600)
		mustNoError(t, os.Chmod(path, 0640)) // the same bytes, a new observation
		return snapshot, err
	}
	want := EventReloadError + `:config file "` + path + `": failed to parse TOML`
	if events := polled(c, w, ch); len(events) != 2 || !strings.HasPrefix(events[0], want) || events[1] != events[0] {
		t.Errorf("a watcher's refusal a load outdated, its bytes read again: events %q", events)
	}
}

// Build keeps the file it did not find, so a watcher finds it later. A file
// that was never applied is not reported deleted; one that was is, once.
func TestWatcherFollowsAFileThatComesLater(t *testing.T) {
	type C struct {
		Value int64 `toml:"value"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
	if c == nil || !errors.Is(err, ErrConfigNotFound) || c.Document() != nil {
		t.Fatalf("Build without its file: %v", err)
	}
	ch := c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})
	defer c.StopAutoUpdate()
	if events := polled(c, c.watcher, ch); events != nil || !c.IsWatching() {
		t.Fatalf("no file yet: events %q, watching %v", events, c.IsWatching())
	}
	writeTestFile(t, path, []byte("value = 1\n"), 0600)
	if events := polled(c, c.watcher, ch); !slices.Equal(events, []string{"value"}) || string(c.Document()) != "value = 1\n" {
		t.Fatalf("the file came: events %q, document %q", events, c.Document())
	}
	mustNoError(t, os.Remove(path))
	if events := polled(c, c.watcher, ch); !slices.Equal(events, []string{EventFileDeleted}) {
		t.Fatalf("the file went: events %q", events)
	}
}

// A load of the file being watched keeps the watcher and its subscriptions,
// under other checks too; a load of another file, or of a store that is no
// file, ends them
func TestLoadOfTheWatchedFileKeepsItsWatcher(t *testing.T) {
	c, path := watcherFixture(t)
	ch := c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})
	defer c.StopAutoUpdate()
	w := c.watcher
	mustNoError(t, c.LoadFile(path))
	c.SetSecurityOptions(SecurityOptions{MaxFileSize: 1 << 10})
	mustNoError(t, c.LoadFile(path))
	writeTestFile(t, path, []byte("value=2\n"), 0600)
	if events := polled(c, w, ch); !slices.Equal(events, []string{"value"}) || c.watcher != w {
		t.Fatalf("after two loads of the watched file: events %q, the same watcher %v", events, c.watcher == w)
	}
	for _, other := range []Store{FileStore{Path: path + ".other"}, &memStore{}} {
		mustNoError(t, other.Store([]byte("value=3\n")))
		mustNoError(t, c.LoadStore(other))
		if len(polled(c, w, ch)) != 0 || !closed(ch) || c.IsWatching() {
			t.Fatalf("a load of %T: the subscription is closed %v, watching %v", other, closed(ch), c.IsWatching())
		}
		ch = c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})
		w = c.watcher
	}
	if !closed(ch) {
		t.Fatal("a store that is no file is watched")
	}
}

// The watcher follows the file as it was loaded, by LoadStore, LoadUpgraded or
// Build: a FileStore the program handed in by pointer and changed after is not
// followed to its new name or checks
func TestWatcherFollowsTheFileAsLoaded(t *testing.T) {
	c, path := watcherFixture(t)
	loaded := &FileStore{Path: path}
	mustNoError(t, c.LoadStore(loaded))
	u, other := watcherFixture(t)
	upgraded := &FileStore{Path: other}
	if _, err := u.LoadUpgraded(upgraded); err != nil {
		t.Fatal(err)
	}
	built := &FileStore{Path: filepath.Join(t.TempDir(), "c.toml")}
	b, err := NewBuilder().WithDefaults(&struct {
		Value uint8 `toml:"value"`
	}{}).WithStore(built).WithArgs(nil).Build()
	if !errors.Is(err, ErrConfigNotFound) {
		t.Fatal(err)
	}
	for _, each := range []struct {
		c     *Config
		store *FileStore
	}{{c, loaded}, {u, upgraded}, {b, built}} {
		ch := each.c.WatchWithOptions(WatchOptions{PollInterval: time.Hour})
		path := each.store.Path
		each.store.Path, each.store.Security.MaxFileSize = path+".other", 4
		writeTestFile(t, path, []byte("value=2\n"), 0600)
		if events := polled(each.c, each.c.watcher, ch); !slices.Equal(events, []string{"value"}) {
			t.Errorf("%s changed after its load: events %q", path, events)
		}
		each.c.StopAutoUpdate()
	}
}

// closed reports a subscription that was ended, without waiting on an open one
func closed(ch <-chan string) bool {
	select {
	case _, open := <-ch:
		return !open
	default:
		return false
	}
}

// Unwatch closes one subscription and frees its place; the others go on
func TestUnwatchReleasesOneSubscription(t *testing.T) {
	c, path := watcherFixture(t)
	c.AutoUpdateWithOptions(WatchOptions{PollInterval: time.Hour, MaxWatchers: 2})
	defer c.StopAutoUpdate()
	gone, kept := c.Watch(), c.Watch()
	c.Unwatch(gone)
	c.Unwatch(gone)
	if !closed(gone) || c.WatcherCount() != 1 {
		t.Fatalf("after Unwatch: the subscription is closed %v, %d subscribers", closed(gone), c.WatcherCount())
	}
	next := c.Watch()
	writeTestFile(t, path, []byte("value=2\n"), 0600)
	c.watcher.checkAndReload(c)
	for name, ch := range map[string]<-chan string{"the one kept": kept, "the one in its place": next} {
		if len(ch) != 1 || <-ch != "value" {
			t.Errorf("%s got no event", name)
		}
	}
}

// A subscription's buffer holds a reload whole, an event a path and the mode's,
// for a subscriber that reads only afterward
func TestSubscriptionHoldsAWholeReload(t *testing.T) {
	const paths = 3 * WatchChannelBuffer
	text := func(value int) (text string) {
		for i := range paths {
			text += fmt.Sprintf("v%d = %d\n", i, value)
		}
		return text
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte(text(1)), 0600)
	c := New()
	for i := range paths {
		mustNoError(t, c.Register(fmt.Sprintf("v%d", i), int64(0)))
	}
	mustNoError(t, c.LoadFile(path))
	ch := c.WatchWithOptions(WatchOptions{PollInterval: time.Hour, VerifyPermissions: true})
	defer c.StopAutoUpdate()
	c.watcher.checkAndReload(c)
	writeTestFile(t, path, []byte(text(2)), 0600)
	mustNoError(t, os.Chmod(path, 0640))
	if events := polled(c, c.watcher, ch); len(events) != paths+1 || events[0] != EventPermissionsChanged {
		t.Fatalf("%d events of %d, the first %q", len(events), paths+1, events[:1])
	}
}

// stood lets w take the stat of its last read for one it first saw d ago: an
// hour is long past the window, an hour ahead keeps a poll inside it
func stood(w *watcher, d time.Duration) { w.since = time.Now().Add(-d) }

// A poll by stat reads the file until it has seen its stat stand the window, then
// only once that moved: an edit that moves none is seen inside the window and,
// past it, at the file's next change, whose stat is new; a read that finds the
// stat unmoved keeps its first sight. It rests on no read that failed. A poll by
// content, which an unknown check is, reads every time.
func TestAPollByStatReadsOnlyAFileThatMoved(t *testing.T) {
	type told struct {
		reads  int // of two polls
		events []string
		value  int64
	}
	for _, check := range []WatchCheck{CheckStat, CheckContent, CheckContent + 1} {
		c, path := watcherFixture(t)
		w := manualWatcher(t, c, path)
		w.opts.Check, w.opts.ReloadTimeout = check, time.Hour // a read is timed from its start, not its deadline
		ch := w.subscribe(1)
		reads, forged := 0, "" // forged is what a read finds in the file, its stat as it was
		var failing error
		w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
			reads++
			snapshot, err := file.read(ctx)
			if err == nil && forged != "" {
				snapshot.data, snapshot.digest = []byte(forged), digestOf([]byte(forged))
			}
			if err == nil {
				err = failing
			}
			return snapshot, err
		}
		failed := reloadError(fileError(path, errors.New("unread")))
		dated := time.Now().Add(-time.Hour) // the file's own times tell a poll nothing
		for _, step := range []struct {
			name          string
			do            func()
			stat, content told
		}{
			{"a file first seen", func() { mustNoError(t, os.Chtimes(path, dated, dated)) }, told{2, nil, 1}, told{2, nil, 1}},
			{"an edit inside the window that moves no stat", func() { stood(w, -time.Hour); forged = "value=2\n" }, told{2, []string{"value"}, 2}, told{2, []string{"value"}, 2}},
			{"the stat past the window", func() { stood(w, time.Hour) }, told{0, nil, 2}, told{2, nil, 2}},
			{"an edit there that moves no stat", func() { forged = "value=3\n" }, told{0, nil, 2}, told{2, []string{"value"}, 3}},
			{"the file's next change", func() { mustNoError(t, os.Chtimes(path, dated, dated.Add(time.Minute))) }, told{2, []string{"value"}, 3}, told{2, nil, 3}},
			{"a read that finds the stat as first seen an hour before", func() { stood(w, time.Hour); w.seenAt = w.since }, told{1, nil, 3}, told{2, nil, 3}},
			{"reads that fail", func() { stood(w, -time.Hour); failing = errors.New("unread") }, told{2, []string{failed}, 3}, told{2, []string{failed}, 3}},
			{"the stat past the window of a read that failed", func() { stood(w, time.Hour); failing = nil }, told{2, nil, 3}, told{2, nil, 3}},
		} {
			want := step.content
			if check == CheckStat {
				want = step.stat
			}
			step.do()
			before := reads
			events := polled(c, w, ch)
			if value, _ := c.Get("value"); reads-before != want.reads || !slices.Equal(events, want.events) || value != want.value {
				t.Fatalf("check %d, %s: %d reads, events %q, value %v, want %d, %q, %d", check, step.name, reads-before, events, value, want.reads, want.events, want.value)
			}
		}
	}
}

// A poll by stat does not rest on what it observed and has not handled: an edit
// still inside its debounce is read again past the window, and published
func TestAPollByStatGoesOnUntilWhatItObservedIsHandled(t *testing.T) {
	c, path := watcherFixture(t)
	w := manualWatcher(t, c, path)
	w.opts.Debounce = time.Hour
	ch := w.subscribe(1)
	writeTestFile(t, path, []byte("value=2\n"), 0600)
	w.checkAndReload(c)
	stood(w, time.Hour)
	w.observedAt = time.Now().Add(-2 * time.Hour)
	if events := polled(c, w, ch); !slices.Equal(events, []string{"value"}) {
		t.Fatalf("an edit past its debounce, the file at rest since: events %q", events)
	}
}

// A poll by stat rests on a stat the watcher first saw two seconds or more before
// its last read began, by its own clock: when the file is dated tells it nothing
func TestAPollByStatTrustsAStatThatStoodItsWindow(t *testing.T) {
	c, path := watcherFixture(t)
	w := manualWatcher(t, c, path)
	for _, tc := range []struct {
		name  string
		dated time.Duration // the file's times, from now
		stood time.Duration // from the stat's first sight to the last read
		rests bool
	}{
		{"first seen by its last read", 0, -time.Millisecond, false},
		{"short of the window", 0, settle - 1, false},
		{"the window", 0, settle, true},
		{"dated ahead, the window", time.Hour, settle, true},
		{"dated back, short of the window", -time.Hour, settle - 1, false},
	} {
		dated := time.Now().Add(tc.dated)
		mustNoError(t, os.Chtimes(path, dated, dated))
		w.checkAndReload(c)
		if w.since = w.seenAt.Add(-tc.stood); w.rests() != tc.rests {
			t.Errorf("%s: rests %v", tc.name, !tc.rests)
		}
	}
}

// tick waits until the file system dates a change apart from the last one: an
// edit past the window comes at least a grain of its clock after the last
func tick(t *testing.T, dir string) {
	probe := filepath.Join(dir, "tick")
	writeTestFile(t, probe, []byte{0}, 0600)
	first, err := os.Stat(probe)
	for now := first; err == nil && now.ModTime().Equal(first.ModTime()); now, err = os.Stat(probe) {
		writeTestFile(t, probe, []byte{0}, 0600)
	}
	mustNoError(t, err)
}

// Whatever a writer does to the file, a poll by stat past its window tells what
// a poll by content tells and leaves the same value, in fewer reads: an edit, one
// with the modification time put back (of the same size where the host tells a
// change time), a mode, an owner, a deletion, a replacement dated as its file
func TestAPollByStatTellsWhatAPollByContentTells(t *testing.T) {
	texts := []string{"value=1\n", "value=2\n", "value=3\n", "value=40\n", "value=256\n", "value=\n"}
	modes := []os.FileMode{0600, 0640, 0644}
	var reads [2]int
	for seed := range uint64(8) {
		rng := rand.New(rand.NewPCG(seed, 0))
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		writeTestFile(t, path, []byte(texts[0]), 0600)
		var configs [2]*Config
		var watchers [2]*watcher
		var told [2]<-chan string
		for i, check := range []WatchCheck{CheckStat, CheckContent} {
			c := New()
			if os.Geteuid() == 0 { // root gives the file away below: refused then, which both tell
				c.SetSecurityOptions(SecurityOptions{EnforceFileOwnership: true})
			}
			mustNoError(t, c.Register("value", uint8(0)))
			mustNoError(t, c.LoadFile(path))
			w := manualWatcher(t, c, path)
			w.opts.Check, w.opts.VerifyPermissions = check, true
			w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
				reads[i]++
				return file.read(ctx)
			}
			configs[i], watchers[i], told[i] = c, w, w.subscribe(1)
		}
		for step := range 24 {
			stood(watchers[0], time.Hour)
			tick(t, dir)
			info, err := os.Stat(path)
			text := texts[rng.IntN(len(texts))]
			did := "nothing"
			switch op := rng.IntN(8); {
			case op == 0:
			case op == 1 || err != nil:
				did = "a write of " + text
				writeTestFile(t, path, []byte(text), 0600)
			case op == 2 && (!changedAt(info).IsZero() || int64(len(text)) != info.Size()):
				did = "its time put back after a write of " + text
				writeTestFile(t, path, []byte(text), 0600)
				mustNoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			case op == 3:
				did = "a mode"
				mustNoError(t, os.Chmod(path, modes[rng.IntN(len(modes))]))
			case op == 4:
				did = "a deletion"
				mustNoError(t, os.Remove(path))
			case op == 5:
				did = "a replacement by " + text
				writeTestFile(t, path+".new", []byte(text), 0600)
				mustNoError(t, os.Chtimes(path+".new", info.ModTime(), info.ModTime()))
				mustNoError(t, os.Rename(path+".new", path))
			case op == 6:
				did = "a touch"
				mustNoError(t, os.Chtimes(path, time.Now(), time.Now()))
			case os.Geteuid() == 0:
				did = "an owner"
				mustNoError(t, os.Chown(path, 12345*rng.IntN(2), 12345))
			}
			var events [2][]string
			var value [2]any
			for i, w := range watchers {
				events[i] = polled(configs[i], w, told[i])
				value[i], _ = configs[i].Get("value")
			}
			if !slices.Equal(events[0], events[1]) || value[0] != value[1] {
				t.Fatalf("seed %d, step %d, %s: by stat events %q and value %v, by content %q and %v", seed, step, did, events[0], value[0], events[1], value[1])
			}
		}
	}
	if reads[0] >= reads[1] {
		t.Fatalf("polls by stat read the file %d times, polls by content %d", reads[0], reads[1])
	}
}
