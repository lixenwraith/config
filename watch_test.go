package config

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Real watcher tests wait for events; debounce and timeout cases use manualWatcher.
const (
	testPollInterval = DefaultPollInterval / 10
	testDebounce     = DefaultDebounce / 10
	testWatchTimeout = 2 * DefaultPollInterval
)

// A watcher applies an edit and tells its paths, however it tells a change
func TestAutoUpdate(t *testing.T) {
	for name, opts := range watchedEveryWay {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			autoUpdates(t, opts)
		})
	}
}

// watchedEveryWay is the watcher by each check, at the poll interval and woken
// by the system's reports, which is the poll interval where the host has none
var watchedEveryWay = map[string]WatchOptions{
	"by stat":              {Check: CheckStat},
	"by content":           {Check: CheckContent},
	"by stat, notified":    {Check: CheckStat, Notify: SystemNotify},
	"by content, notified": {Check: CheckContent, Notify: SystemNotify},
}

func autoUpdates(t *testing.T, way WatchOptions) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "test.toml")

	initialConfig := `
[server]
port = 8080
host = "localhost"

[features]
enabled = true
`
	writeTestFile(t, configPath, []byte(initialConfig), 0644)

	type TestConfig struct {
		Server struct {
			Port int    `toml:"port"`
			Host string `toml:"host"`
		} `toml:"server"`
		Features struct {
			Enabled bool `toml:"enabled"`
		} `toml:"features"`
	}

	defaults := &TestConfig{}
	defaults.Server.Port = 3000
	defaults.Server.Host = "0.0.0.0"

	cfg, err := NewBuilder().
		WithDefaults(defaults).
		WithFile(configPath).
		Build()
	mustNoError(t, err)

	port, exists := cfg.Get("server.port")
	if !exists {
		t.Errorf("exists should be true")
	}
	checkEqual(t, port, int64(8080))

	opts := WatchOptions{
		PollInterval: testPollInterval,
		Debounce:     testDebounce,
		MaxWatchers:  10,
		Check:        way.Check,
		Notify:       way.Notify,
	}
	cfg.AutoUpdateWithOptions(opts)
	defer cfg.StopAutoUpdate()

	changes := cfg.Watch()

	updatedConfig := `
[server]
port = 9090
host = "0.0.0.0"

[features]
enabled = false
`
	writeTestFile(t, configPath, []byte(updatedConfig), 0644)

	// Wait for publication events, without a collector goroutine or fixed sleep.
	changedPaths := make(map[string]bool)
	for range 3 {
		changedPaths[receiveWatchEvent(t, changes)] = true
	}

	port, _ = cfg.Get("server.port")
	checkEqual(t, port, int64(9090))

	host, _ := cfg.Get("server.host")
	checkEqual(t, host, "0.0.0.0")

	enabled, _ := cfg.Get("features.enabled")
	checkEqual(t, enabled, false)

	expectedChanges := []string{"server.port", "server.host", "features.enabled"}
	for _, path := range expectedChanges {
		if !(changedPaths[path]) {
			t.Errorf("changedPaths[path] should be true: %s", fmt.Sprintf("Expected change notification for %s", path))
		}
	}
}

func TestMaxWatchers(t *testing.T) {
	cfg := New()
	cfg.Register("test", "value")

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "test.toml")
	writeTestFile(t, configPath, []byte(`test = "value"`), 0644)
	mustNoError(t, cfg.LoadFile(configPath))

	opts := WatchOptions{
		PollInterval: testPollInterval,
		MaxWatchers:  3,
	}
	cfg.AutoUpdateWithOptions(opts)
	defer cfg.StopAutoUpdate()

	for i := range 4 {
		ch := cfg.Watch()
		select {
		case _, ok := <-ch:
			if ok || i < 3 {
				t.Errorf("subscriber %d closed unexpectedly or received a spurious event", i)
			}
		default:
			if i == 3 {
				t.Error("excess subscriber was not closed synchronously")
			}
		}
	}

	checkEqual(t, cfg.WatcherCount(), 3)
}

func TestRapidDebounce(t *testing.T) {
	cfg, path := watcherFixture(t)
	w := manualWatcher(t, cfg, path)
	w.opts.Debounce = time.Hour
	changes := w.subscribe(1)
	for i := 2; i <= 5; i++ {
		writeTestFile(t, path, []byte(fmt.Sprintf("value = %d", i)), 0600)
		w.checkAndReload(cfg)
		if len(changes) != 0 {
			t.Fatal("change published before the quiet interval")
		}
	}
	w.observedAt = time.Now().Add(-2 * time.Hour)
	w.checkAndReload(cfg)
	checkEqual(t, receiveWatchEvent(t, changes), "value")
	if len(changes) != 0 {
		t.Fatal("debounced changes emitted multiple events")
	}
	value, _ := cfg.Get("value")
	checkEqual(t, value, int64(5))
}

func TestWatchWithoutFile(t *testing.T) {
	cfg := New()
	cfg.Register("test", "value")

	ch := cfg.Watch()

	select {
	case _, ok := <-ch:
		if ok {
			t.Errorf("ok should be false: %s", "Channel should be closed when no file to watch")
		}
	case <-time.After(10 * time.Millisecond):
		t.Error("Channel should be closed immediately")
	}

	if cfg.IsWatching() {
		t.Errorf("cfg.IsWatching() should be false")
	}
}

// Subscribers, writers and readers at once leave a watcher running, however it
// tells a change
func TestConcurrentWatchOperations(t *testing.T) {
	for name, opts := range watchedEveryWay {
		t.Run(name, func(t *testing.T) { concurrentWatches(t, opts) })
	}
}

func concurrentWatches(t *testing.T, way WatchOptions) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "test.toml")
	writeTestFile(t, configPath, []byte(`value = 1`), 0644)

	cfg := New()
	cfg.Register("value", 0)
	mustNoError(t, cfg.LoadFile(configPath))

	opts := WatchOptions{
		PollInterval: testDebounce,
		MaxWatchers:  50,
		Check:        way.Check,
		Notify:       way.Notify,
	}
	cfg.AutoUpdateWithOptions(opts)
	defer cfg.StopAutoUpdate()

	var wg sync.WaitGroup
	errors := make(chan error, 100)

	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			ch := cfg.Watch()
			if ch == nil {
				errors <- fmt.Errorf("watcher %d: got nil channel", id)
				return
			}

			select {
			case <-ch:
				// OK, got a change
			case <-time.After(10 * time.Millisecond):
				// OK, no changes yet
			}
		}(i)
	}

	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			content := fmt.Sprintf(`value = %d`, id+10)
			if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
				errors <- fmt.Errorf("writer %d: %v", id, err)
			}
		}(i)
	}

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			if !cfg.IsWatching() {
				errors <- fmt.Errorf("checker %d: IsWatching returned false", id)
			}
		}(i)
	}

	wg.Wait()
	close(errors)

	var errs []error
	for err := range errors {
		errs = append(errs, err)
	}
	if got := len(errs); got != 0 {
		t.Errorf("length = %d, want %d: %s", got, 0, "Concurrent operations should not produce errors")
	}
}

func TestStopAutoUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "test.toml")
	writeTestFile(t, configPath, []byte(`test = "value"`), 0644)

	cfg := New()
	cfg.Register("test", "value")
	mustNoError(t, cfg.LoadFile(configPath))

	cfg.AutoUpdate()
	checkWatchingState(t, cfg, true, "Watcher should be active after first start")

	ch := cfg.Watch()

	cfg.StopAutoUpdate()

	checkWatchingState(t, cfg, false, "Watcher should be inactive after stop")
	checkEqual(t, cfg.WatcherCount(), 0)

	select {
	case _, ok := <-ch:
		if ok {
			t.Errorf("ok should be false: %s", "Channel should be closed after stop")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("watch channel did not close after stop")
	}

	cfg.AutoUpdate()
	checkWatchingState(t, cfg, true, "Watcher should be active after restart")
	cfg.StopAutoUpdate()
}

// notifyPoll is the poll interval of the tests of a Notifier: under the least a
// program may set, so that a watcher comes to rest in a few of them
const notifyPoll = MinPollInterval / 10

// notifiedWatcher starts a watcher of path woken by SystemNotify, or by the Notifier
// set gives it before the loop runs, with no poll beneath the reports unless
// set gives one. It returns the subscription and the count of the polls, each
// of which starts the Notifier anew and finds its stat stood its window.
func notifiedWatcher(t *testing.T, c *Config, path string, set func(*watcher)) (<-chan string, *atomic.Int64) {
	t.Helper()
	w, polls := manualWatcher(t, c, path), new(atomic.Int64)
	w.opts.PollInterval, w.opts.VerifyPermissions, w.opts.Notify, w.every = notifyPoll, true, SystemNotify, time.Hour
	if set != nil {
		set(w)
	}
	notify := w.opts.Notify
	w.opts.Notify = func(path string, wake func()) (func(), error) {
		polls.Add(1)
		stood(w, time.Hour)
		return notify(path, wake)
	}
	ch := w.subscribe(1)
	go w.watchLoop(c)
	return ch, polls
}

// systemReports skips a test on a host that reports no change
func systemReports(t *testing.T) {
	t.Helper()
	stop, err := SystemNotify(filepath.Join(t.TempDir(), "none.toml"), func() {})
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("the host reports no change")
	}
	mustNoError(t, err)
	stop()
}

// SystemNotify tells of a file once it is made where none was, and nothing at
// its stop; it is an error for a file in no directory and for one the program
// may not read
func TestSystemNotifyTellsOfWhatItCanWatch(t *testing.T) {
	systemReports(t)
	path := filepath.Join(t.TempDir(), "c.toml")
	woke := make(chan struct{}, 1)
	wake := func() {
		select {
		case woke <- struct{}{}:
		default:
		}
	}
	stop, err := SystemNotify(path, wake)
	mustNoError(t, err)
	writeTestFile(t, path, []byte("value=1\n"), 0600)
	select {
	case <-woke:
	case <-time.After(testWatchTimeout):
		t.Fatal("a file made where none was: no report")
	}
	stop()
	stop, err = SystemNotify(path, wake)
	mustNoError(t, err)
	stop()
	select {
	case <-woke:
		t.Fatal("a stop was told as a report")
	case <-time.After(3 * notifyPoll):
	}
	mustNoError(t, os.Chmod(path, 0))
	for name, at := range map[string]string{"in no directory": filepath.Join(path, "none", "c.toml"), "the program may not read": path} {
		if at == path && os.Geteuid() == 0 {
			continue // root reads every file
		}
		if stop, err := SystemNotify(at, wake); err == nil {
			stop()
			t.Errorf("a file %s: reports", name)
		}
	}
}

// rested waits until the watcher has polled, and then not for three intervals:
// it is at rest, or the test fails
func rested(t *testing.T, polls *atomic.Int64) {
	t.Helper()
	for deadline := time.Now().Add(testWatchTimeout); ; {
		before := polls.Load()
		if time.Sleep(3 * notifyPoll); before > 0 && polls.Load() == before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watcher polls on: %d polls", polls.Load())
		}
	}
}

// polling fails unless the watcher goes on polling
func polling(t *testing.T, polls *atomic.Int64) {
	t.Helper()
	before := polls.Load()
	for deadline := time.Now().Add(testWatchTimeout); polls.Load() < before+3; time.Sleep(notifyPoll) {
		if time.Now().After(deadline) {
			t.Fatalf("the watcher rests: %d polls", polls.Load()-before)
		}
	}
}

// Woken by SystemNotify a watcher at rest polls nothing, and the system's
// report of a change wakes it: an edit, a replacement by rename, a deletion and
// the file made again, each watched from then on, a mode, a link's file changed
// where it is and the link itself, its directory replaced, and its directory
// removed or closed, which it polls for until it is back and watched again
func TestAReportWakesAWatcherAtRest(t *testing.T) {
	systemReports(t)
	type step struct {
		do      func(t *testing.T, dir, path string)
		event   string // "" for none
		polling bool   // before it the watcher polls, with nothing to watch
		user    bool   // root is closed out of nothing
	}
	write := func(text string) func(*testing.T, string, string) {
		return func(t *testing.T, _, path string) { writeTestFile(t, path, []byte(text), 0600) }
	}
	real := func(dir string) string { return filepath.Join(dir, "real", "r.toml") } // what the link names
	for name, steps := range map[string][]step{
		"an edit": {{do: write("value=2\n"), event: "value"}},
		"a replacement by rename, and an edit of the file put there": {
			{event: "value", do: func(t *testing.T, _, path string) {
				writeTestFile(t, path+".new", []byte("value=2\n"), 0600)
				mustNoError(t, os.Rename(path+".new", path))
			}},
			{do: write("value=3\n"), event: "value"},
		},
		"a deletion, the file made again, and an edit of it": {
			{do: func(t *testing.T, _, path string) { mustNoError(t, os.Remove(path)) }, event: EventFileDeleted},
			{do: write("value=2\n"), event: "value"},
			{do: write("value=3\n"), event: "value"},
		},
		"a mode": {{do: func(t *testing.T, _, path string) { mustNoError(t, os.Chmod(path, 0640)) }, event: EventPermissionsChanged}},
		"a link's file edited, its mode, replaced and renamed in its own directory; the link removed, made, renamed": {
			{do: func(t *testing.T, dir, path string) {
				mustNoError(t, os.Mkdir(filepath.Dir(real(dir)), 0700))
				writeTestFile(t, real(dir), []byte("value=2\n"), 0600)
				mustNoError(t, os.Remove(path))
				mustNoError(t, os.Symlink(real(dir), path))
			}, event: "value"},
			{do: func(t *testing.T, dir, _ string) { writeTestFile(t, real(dir), []byte("value=3\n"), 0600) }, event: "value"},
			{do: func(t *testing.T, dir, _ string) { mustNoError(t, os.Chmod(real(dir), 0640)) }, event: EventPermissionsChanged},
			{do: func(t *testing.T, dir, _ string) {
				writeTestFile(t, real(dir)+".new", []byte("value=4\n"), 0640)
				mustNoError(t, os.Rename(real(dir)+".new", real(dir)))
			}, event: "value"},
			{do: func(t *testing.T, dir, _ string) { mustNoError(t, os.Rename(real(dir), real(dir)+".away")) }, event: EventFileDeleted},
			{do: func(t *testing.T, dir, path string) {
				writeTestFile(t, real(dir), []byte("value=5\n"), 0640)
				mustNoError(t, os.Remove(path))
				mustNoError(t, os.Symlink(real(dir), path))
			}, event: "value"},
			{do: func(t *testing.T, _, path string) { mustNoError(t, os.Remove(path)) }, event: EventFileDeleted},
			{do: func(t *testing.T, dir, path string) {
				writeTestFile(t, real(dir), []byte("value=6\n"), 0640)
				mustNoError(t, os.Symlink(real(dir), path))
			}, event: "value"},
			{do: func(t *testing.T, _, path string) { mustNoError(t, os.Rename(path, path+".away")) }, event: EventFileDeleted},
			{do: func(t *testing.T, dir, path string) {
				writeTestFile(t, real(dir), []byte("value=7\n"), 0640)
				mustNoError(t, os.Rename(path+".away", path))
			}, event: "value"},
		},
		"a link to its own directory, and a file in its place": {
			{do: func(t *testing.T, _, path string) {
				mustNoError(t, os.Remove(path))
				mustNoError(t, os.Symlink(".", path))
			}, event: EventReloadError},
			{do: func(t *testing.T, _, path string) {
				writeTestFile(t, path+".new", []byte("value=2\n"), 0600)
				mustNoError(t, os.Rename(path+".new", path))
			}, event: "value"},
		},
		"its directory replaced": {
			{event: "value", do: func(t *testing.T, dir, path string) {
				mustNoError(t, os.Mkdir(dir+".new", 0700))
				writeTestFile(t, filepath.Join(dir+".new", filepath.Base(path)), []byte("value=2\n"), 0600)
				mustNoError(t, os.Rename(dir, dir+".old"))
				mustNoError(t, os.Rename(dir+".new", dir))
			}},
			{do: write("value=3\n"), event: "value"},
		},
		"its directory removed and made again": {
			{do: func(t *testing.T, dir, _ string) { mustNoError(t, os.RemoveAll(dir)) }, event: EventFileDeleted},
			{polling: true, event: "value", do: func(t *testing.T, dir, path string) {
				mustNoError(t, os.Mkdir(dir, 0700))
				writeTestFile(t, path, []byte("value=2\n"), 0600)
			}},
			{do: write("value=3\n"), event: "value"},
		},
		"its directory, empty, removed and made again": {
			{do: func(t *testing.T, _, path string) { mustNoError(t, os.Remove(path)) }, event: EventFileDeleted},
			{do: func(t *testing.T, dir, _ string) { mustNoError(t, os.Remove(dir)) }},
			{polling: true, event: "value", do: func(t *testing.T, dir, path string) {
				mustNoError(t, os.Mkdir(dir, 0700))
				writeTestFile(t, path, []byte("value=2\n"), 0600)
			}},
		},
		"its directory closed to the program, and opened": {
			{user: true, do: func(t *testing.T, dir, _ string) { mustNoError(t, os.Chmod(dir, 0)) }, event: EventReloadError},
			{polling: true, event: "value", do: func(t *testing.T, dir, path string) {
				mustNoError(t, os.Chmod(dir, 0700))
				writeTestFile(t, path, []byte("value=2\n"), 0600)
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "dir")
			path := filepath.Join(dir, "config.toml")
			mustNoError(t, os.Mkdir(dir, 0700))
			t.Cleanup(func() { os.Chmod(dir, 0700) }) // a step that failed may leave it closed
			writeTestFile(t, path, []byte("value=1\n"), 0600)
			c := New()
			mustNoError(t, c.Register("value", uint8(0)))
			mustNoError(t, c.LoadFile(path))
			// The debounce holds what a poll reads between a write's truncation and its text
			ch, polls := notifiedWatcher(t, c, path, func(w *watcher) { w.opts.Debounce = 2 * notifyPoll })
			for i, step := range steps {
				if step.user && os.Geteuid() == 0 {
					t.Skip("root reads every directory")
				}
				if step.polling {
					polling(t, polls)
				} else {
					rested(t, polls)
				}
				if step.do(t, dir, path); step.event == "" {
					continue
				}
				event := receiveWatchEvent(t, ch)
				if event == EventFileDeleted && step.event != event {
					event = receiveWatchEvent(t, ch) // seen between two renames, or a removal and a link
				}
				if event, _, _ = strings.Cut(event, ":"); event != step.event {
					t.Fatalf("step %d: event %q, want %q", i, event, step.event)
				}
			}
			rested(t, polls)
		})
	}
}

// What the system reports before a poll, the poll stands for: a write of the
// file during the poll its replacement woke, read by that poll, wakes no other;
// and a file moved away is watched no more
func TestAPollStandsForWhatWasReportedBeforeIt(t *testing.T) {
	systemReports(t)
	c, path := watcherFixture(t)
	ch, polls := notifiedWatcher(t, c, path, func(w *watcher) {
		w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
			if data, _ := os.ReadFile(path); string(data) == "value=2\n" {
				writeTestFile(t, path, []byte("value=3\n"), 0600)
			}
			return file.read(ctx)
		}
	})
	rested(t, polls)
	before := polls.Load()
	staged := filepath.Join(t.TempDir(), "staged.toml") // elsewhere: its making tells the directory nothing
	writeTestFile(t, staged, []byte("value=2\n"), 0600)
	mustNoError(t, os.Rename(staged, path))
	if event := receiveWatchEvent(t, ch); event != "value" {
		t.Fatalf("event %q", event)
	}
	rested(t, polls)
	if value, _ := c.Get("value"); value != int64(3) || polls.Load() != before+2 {
		t.Fatalf("value %v after %d polls, want 3 after the poll the replacement woke and the one after", value, polls.Load()-before)
	}
	mustNoError(t, os.Rename(path, path+".old"))
	if event := receiveWatchEvent(t, ch); event != EventFileDeleted {
		t.Fatalf("event %q", event)
	}
	rested(t, polls)
	before = polls.Load()
	writeTestFile(t, path+".old", []byte("value=4\n"), 0600)
	mustNoError(t, os.Chmod(path+".old", 0640))
	if rested(t, polls); polls.Load() != before {
		t.Fatalf("the file moved away, written: %d polls", polls.Load()-before)
	}
}

// Whatever a writer does to the file, a watcher woken by SystemNotify tells
// what a poll by content tells, in that order, leaves the same value, and
// rests: one that judges by stat and one that judges by content
func TestANotifiedWatcherTellsWhatAPollByContentTells(t *testing.T) {
	systemReports(t)
	texts := []string{"value=1\n", "value=2\n", "value=3\n", "value=40\n", "value=256\n", "value=\n"}
	modes := []os.FileMode{0600, 0640, 0644}
	for seed, check := range []WatchCheck{CheckStat, CheckContent} {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(uint64(seed), 1))
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			writeTestFile(t, path, []byte(texts[0]), 0600)
			var configs [2]*Config
			for i := range configs {
				configs[i] = New()
				mustNoError(t, configs[i].Register("value", uint8(0)))
				mustNoError(t, configs[i].LoadFile(path))
			}
			// The debounce holds what a poll reads between a write's truncation and its text
			ch, polls := notifiedWatcher(t, configs[0], path, func(w *watcher) { w.opts.Check, w.opts.Debounce = check, 2*notifyPoll })
			byContent := manualWatcher(t, configs[1], path)
			byContent.opts.Check, byContent.opts.VerifyPermissions = CheckContent, true
			told := byContent.subscribe(1)
			did := "nothing"
			for step := range 12 {
				if rested(t, polls); len(ch) != 0 {
					t.Fatalf("step %d, after %s: told %q, which no poll by content tells", step, did, <-ch)
				}
				info, err := os.Stat(path)
				text := texts[rng.IntN(len(texts))]
				switch op := rng.IntN(7); {
				case op == 0:
					did = "nothing"
				case op == 1 || err != nil:
					did = "a write of " + text
					writeTestFile(t, path, []byte(text), 0600)
				case op == 2:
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
					mustNoError(t, os.Rename(path+".new", path))
				case op == 6:
					did = "a touch"
					mustNoError(t, os.Chtimes(path, time.Now(), time.Now()))
				}
				for _, want := range polled(configs[1], byContent, told) {
					if event := receiveWatchEvent(t, ch); event != want {
						t.Fatalf("step %d, %s: told %q, by content %q", step, did, event, want)
					}
				}
				got, _ := configs[0].Get("value")
				if want, _ := configs[1].Get("value"); got != want {
					t.Fatalf("step %d, %s: value %v, by content %v", step, did, got, want)
				}
			}
			rested(t, polls)
		})
	}
}

// scripted is a Notifier a test drives: report wakes the watcher through the
// one it started last, late through the one before, and while refusing it gives
// none. It counts those it started and those stopped.
type scripted struct {
	mu             sync.Mutex
	wake, before   func()
	refusing       atomic.Bool
	started, ended atomic.Int64
	starting       atomic.Pointer[func()] // run as each starts, in the watcher's loop
}

func (s *scripted) notify(_ string, wake func()) (func(), error) {
	if s.refusing.Load() {
		return nil, errors.New("no reports here")
	}
	s.mu.Lock()
	s.before, s.wake = s.wake, wake
	s.mu.Unlock()
	if s.started.Add(1); s.starting.Load() != nil {
		(*s.starting.Load())()
	}
	return func() { s.ended.Add(1) }, nil
}

func (s *scripted) report() { s.told(false) }

func (s *scripted) told(late bool) {
	s.mu.Lock()
	wake := s.wake
	if late {
		wake = s.before
	}
	s.mu.Unlock()
	if wake != nil {
		wake()
	}
}

// A burst of reports, going on while the watcher polls, costs the poll it wakes
// and the one a poll interval after, however many they are, reports without end
// two polls an interval, and the report of a Notifier since stopped none. Each
// one started is stopped but the one the watcher rests on, and that by a stop.
func TestABurstOfReportsCostsTwoPolls(t *testing.T) {
	c, path := watcherFixture(t)
	host := new(scripted)
	more := atomic.Int64{}
	burst := func() {
		for n := min(more.Load(), 100); n > 0; n-- {
			more.Add(-1)
			host.report()
		}
	}
	host.starting.Store(&burst)
	_, polls := notifiedWatcher(t, c, path, func(w *watcher) { w.opts.Notify = host.notify })
	rested(t, polls)
	before := polls.Load()
	more.Store(100)
	for range 100 {
		host.report()
	}
	rested(t, polls)
	if polls.Load() != before+2 || host.started.Load() != host.ended.Load()+1 {
		t.Fatalf("two hundred reports cost %d polls; %d Notifiers started, %d stopped", polls.Load()-before, host.started.Load(), host.ended.Load())
	}
	host.told(true)
	if rested(t, polls); polls.Load() != before+2 {
		t.Fatalf("the report of a Notifier since stopped cost %d polls", polls.Load()-before-2)
	}
	more.Store(1 << 40) // every Notifier started reports at once
	host.report()
	if time.Sleep(20 * notifyPoll); polls.Load() > before+60 {
		t.Fatalf("reports without end cost %d polls in twenty poll intervals", polls.Load()-before)
	}
	c.StopAutoUpdate()
	for deadline := time.Now().Add(testWatchTimeout); host.started.Load() != host.ended.Load(); time.Sleep(notifyPoll) {
		if time.Now().After(deadline) {
			t.Fatalf("after a stop %d Notifiers started, %d stopped", host.started.Load(), host.ended.Load())
		}
	}
}

// The poll beneath the reports tells a change no report came of, in the poll
// that finds it and the one after: a report during the first wakes no third.
// It is no more frequent than a poll.
func TestThePollBeneathTellsWhatNoReportDid(t *testing.T) {
	c, path := watcherFixture(t)
	host := new(scripted)
	ch, polls := notifiedWatcher(t, c, path, func(w *watcher) {
		w.opts.Notify, w.every = host.notify, 10*notifyPoll
		w.read = func(file FileStore, ctx context.Context) (*fileSnapshot, error) {
			if data, _ := os.ReadFile(path); string(data) == "value=2\n" {
				host.report()
			}
			return file.read(ctx)
		}
	})
	rested(t, polls)
	writeTestFile(t, path, []byte("value=2\n"), 0600)
	if event := receiveWatchEvent(t, ch); event != "value" {
		t.Fatalf("event %q", event)
	}
	found := polls.Load()
	time.Sleep(5 * notifyPoll)
	if polls.Load() != found+1 {
		t.Fatalf("%d polls after the one that found the edit", polls.Load()-found)
	}
	often, path := watcherFixture(t)
	_, polls = notifiedWatcher(t, often, path, func(w *watcher) { w.opts.Notify, w.every = new(scripted).notify, notifyPoll/100 })
	if time.Sleep(20 * notifyPoll); polls.Load() > 30 {
		t.Fatalf("%d polls in twenty poll intervals", polls.Load())
	}
}

// Where the Notifier gives no reports a watcher polls as one with none, with
// no event of it, asks again at every poll, and rests once it is given them
func TestWithoutReportsAWatcherPolls(t *testing.T) {
	c, path := watcherFixture(t)
	host := new(scripted)
	host.refusing.Store(true)
	ch, polls := notifiedWatcher(t, c, path, func(w *watcher) { w.opts.Notify = host.notify })
	polling(t, polls)
	writeTestFile(t, path, []byte("value=2\n"), 0600)
	if event := receiveWatchEvent(t, ch); event != "value" || len(ch) != 0 {
		t.Fatalf("an edit: event %q, and %d more", event, len(ch))
	}
	polling(t, polls)
	host.refusing.Store(false)
	if rested(t, polls); len(ch) != 0 {
		t.Fatalf("told %q", <-ch)
	}
}

// descriptors counts the process's open descriptors where the host lists them
func descriptors() int {
	for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
		if entries, err := os.ReadDir(dir); err == nil {
			return len(entries)
		}
	}
	return -1
}

// A hundred watchers woken by SystemNotify, each started, seen to open its
// descriptors and stopped after polls that each start it anew, leave none open
// and no goroutine behind
func TestStoppedWatchersLeaveNoDescriptor(t *testing.T) {
	if systemReports(t); descriptors() < 0 {
		t.Skip("the host lists no descriptors")
	}
	c, path := watcherFixture(t)
	until := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(testWatchTimeout); !cond(); time.Sleep(time.Millisecond / 10) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d descriptors, %d goroutines", what, descriptors(), runtime.NumGoroutine())
			}
		}
	}
	// The runtime's poller opens its own at its first use, for good, and what earlier
	// tests left closes behind them: both are let to pass
	if r, w, err := os.Pipe(); err == nil {
		r.Close()
		w.Close()
	}
	runtime.GC()
	settled, routines := 0, 0
	until("the tests before go on", func() bool {
		if open, running := descriptors(), runtime.NumGoroutine(); open != settled || running != routines {
			settled, routines = open, running
			time.Sleep(20 * time.Millisecond)
			return false
		}
		return true
	})
	probe, err := os.Open(os.DevNull)
	mustNoError(t, err)
	listed := descriptors() == settled+1
	if mustNoError(t, probe.Close()); !listed {
		t.Skip("the host lists its first descriptors alone")
	}
	for range 100 { // a start that fails, in no directory, frees at once what it opened
		SystemNotify(filepath.Join(path, "none", "c.toml"), func() {})
	}
	if open := descriptors(); open > settled {
		t.Fatalf("a hundred starts that failed left %d descriptors", open-settled)
	}
	for range 100 {
		before := descriptors()
		w := manualWatcher(t, c, path)
		w.opts.PollInterval, w.opts.Debounce, w.opts.Notify = time.Millisecond, time.Hour, SystemNotify
		writeTestFile(t, path, []byte("value=2\n"), 0600) // never handled: every poll goes on to the next
		go w.watchLoop(c)
		until("a watcher opened nothing", func() bool { return descriptors() > before })
		c.StopAutoUpdate()
		until("a stopped watcher left its descriptors", func() bool { return descriptors() <= before })
	}
	until("goroutines left", func() bool { return runtime.NumGoroutine() <= routines })
}
