package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type WatchOptions struct {
	PollInterval      time.Duration // Minimum 100ms; each poll reads and fingerprints the file.
	Debounce          time.Duration // Quiet interval before publishing a value or error.
	MaxWatchers       int           // Subscriptions at once; a Watch past it gets a closed channel.
	ReloadTimeout     time.Duration // A reload that outlasts it, its validators included, does not publish.
	VerifyPermissions bool          // A change of the group's or others' mode bits is told as permissions_changed.
}

func DefaultWatchOptions() WatchOptions {
	return WatchOptions{DefaultPollInterval, DefaultDebounce, DefaultMaxWatchers, DefaultReloadTimeout, true}
}

type watcher struct {
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	opts       WatchOptions
	path       string // the file followed, as its store names it
	lastMode   os.FileMode
	moded      bool // a read gave lastMode, which may be zero
	watching   atomic.Bool
	watchers   map[int64]chan string
	watcherID  int64
	observed   string
	handled    string
	timeoutKey string
	observedAt time.Time
	read       func(FileStore, context.Context) (*fileSnapshot, error)
}

func normalizeWatchOptions(opts WatchOptions) WatchOptions {
	if opts.PollInterval < MinPollInterval {
		opts.PollInterval = MinPollInterval
	}
	if opts.Debounce < 0 {
		opts.Debounce = 0
	}
	if opts.MaxWatchers <= 0 {
		opts.MaxWatchers = DefaultMaxWatchers
	}
	if opts.ReloadTimeout <= 0 {
		opts.ReloadTimeout = DefaultReloadTimeout
	}
	return opts
}

func (c *Config) AutoUpdate() { c.AutoUpdateWithOptions(DefaultWatchOptions()) }
func (c *Config) AutoUpdateWithOptions(opts WatchOptions) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.startWatcherLocked(opts)
}

// startWatcherLocked starts a watcher of the file the file source's FileStore
// names, unless one runs; another store, like none, is not watched
func (c *Config) startWatcherLocked(opts WatchOptions) {
	file, ok := fileOf(c.store)
	if !ok {
		return
	}
	if c.watcher != nil {
		if c.watcher.path == file.Path && c.watcher.watching.Load() {
			return
		}
		c.watcher.stop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &watcher{ctx: ctx, cancel: cancel, opts: normalizeWatchOptions(opts), path: file.Path, watchers: make(map[int64]chan string), read: FileStore.read}
	w.watching.Store(true)
	c.watcher = w
	go w.watchLoop(c)
}

func (c *Config) StopAutoUpdate() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.watcher != nil {
		c.watcher.stop()
		c.watcher = nil
	}
}

// Watch subscribes to the watcher of the Config's file, starting it first: the
// channel takes each path a reload changes and the Event strings. It is closed
// when the watcher stops, and at once when the Config follows no file.
func (c *Config) Watch() <-chan string { return c.WatchWithOptions(DefaultWatchOptions()) }
func (c *Config) WatchWithOptions(opts WatchOptions) <-chan string {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.startWatcherLocked(opts)
	if c.watcher == nil {
		return closedWatchChannel()
	}
	return c.watcher.subscribe(len(c.items))
}

// Unwatch ends the subscription Watch returned as ch and closes it
func (c *Config) Unwatch(ch <-chan string) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.watcher == nil {
		return
	}
	c.watcher.mu.Lock()
	defer c.watcher.mu.Unlock()
	for id, subscribed := range c.watcher.watchers {
		if subscribed == ch {
			close(subscribed)
			delete(c.watcher.watchers, id)
		}
	}
}

// WatchFile loads path and watches it, with the running watcher's options if any
func (c *Config) WatchFile(path string) error {
	c.mutex.RLock()
	opts := DefaultWatchOptions()
	if c.watcher != nil {
		opts = c.watcher.opts
	}
	c.mutex.RUnlock()
	// A failed load leaves the existing watcher and valid state intact.
	if err := c.LoadFile(path); err != nil {
		return err
	}
	c.AutoUpdateWithOptions(opts)
	return nil
}
func (c *Config) IsWatching() bool {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	return c.watcher != nil && c.watcher.watching.Load()
}
func (c *Config) WatcherCount() int {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	if c.watcher == nil {
		return 0
	}
	c.watcher.mu.Lock()
	defer c.watcher.mu.Unlock()
	return len(c.watcher.watchers)
}
func (w *watcher) watchLoop(c *Config) {
	ticker := time.NewTicker(w.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.checkAndReload(c)
		}
	}
}

// One loop owns observations and debounce state. The file is read and parsed
// under no lock, a reload is a publication, and events go out after it. The
// bytes a load last applied are not judged again, nor bytes it refused until
// another version, a failed read or a deletion comes between.
func (w *watcher) checkAndReload(c *Config) {
	if w.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(w.ctx, w.opts.ReloadTimeout)
	defer cancel()
	c.mutex.RLock()
	file, _ := fileOf(c.store)
	generation, loaded, applied, refused := c.fileGeneration, c.document != nil, c.sum, c.refused
	c.mutex.RUnlock()
	if file.Path != w.path {
		return // a load moved the file source, and its commit stops this watcher
	}
	snapshot, readErr := w.read(file, ctx)
	key := ""
	event := ""
	if readErr != nil {
		key = "error:" + readErr.Error()
		switch {
		case errors.Is(readErr, context.DeadlineExceeded):
			event = EventReloadTimeout
		case !errors.Is(readErr, ErrConfigNotFound):
			event = reloadError(fileError(w.path, readErr))
		case loaded:
			event = EventFileDeleted // a file never applied was never there to go
		}
	} else {
		key = fmt.Sprintf("%x:%o", snapshot.digest, snapshot.info.Mode())
	}
	if key != w.observed {
		w.observed, w.observedAt = key, time.Now()
	}
	if key == w.handled || time.Since(w.observedAt) < w.opts.Debounce {
		return
	}
	if w.ctx.Err() != nil {
		return
	}
	if event == EventReloadTimeout {
		w.notifyTimeout(key)
		return
	}
	// Another version came, or a read failed: the bytes refused before are a new edit when they come back
	if refused != (digest{}) && (readErr != nil || snapshot.digest != refused) {
		c.mutex.Lock()
		if c.refused == refused {
			c.refused = digest{}
		}
		c.mutex.Unlock()
	}
	if readErr != nil {
		if event != "" {
			w.notifyWatchers(event)
		}
		w.handled = key
		return
	}
	// A changed mode is told once, and what the file holds applies all the same
	if mode := snapshot.info.Mode(); w.opts.VerifyPermissions && w.moded && mode&0o077 != w.lastMode&0o077 {
		w.notifyWatchers(EventPermissionsChanged)
	}
	w.lastMode, w.moded = snapshot.info.Mode(), true
	if snapshot.digest == applied || snapshot.digest == refused {
		w.handled = key
		return
	}
	gone := func() bool {
		now, _ := fileOf(c.store)
		return c.watcher != w || now.Path != w.path || c.refused == snapshot.digest || c.sum == snapshot.digest || w.ctx.Err() != nil
	}
	stale := func() bool { return gone() || c.fileGeneration != generation }
	// A refusal is dropped once gone, else told, and noted unless a load committed
	// since the read; a stop needs mutex, so none falls between note and send
	refuse := func(err error) {
		text := reloadError(err)
		c.mutex.Lock()
		defer c.mutex.Unlock()
		if gone() {
			return
		}
		if c.fileGeneration == generation {
			c.refused = snapshot.digest
		}
		w.notifyWatchers(text)
		w.handled = key
	}
	root, err := parse(snapshot.data)
	if err != nil {
		refuse(fileError(w.path, err))
		return
	}
	var done *candidate
	err = c.publish(func(next *candidate) error {
		// One read of both: a stop after a stale() that said no must not read as a refusal
		c.mutex.RLock()
		dropped, err := stale(), ctx.Err()
		c.mutex.RUnlock()
		if dropped {
			return errDropped
		}
		if err != nil {
			return err
		}
		// Again at the swap: the validators may outlast the timeout, and a stop does not wait for them
		next.guard = func() error {
			if stale() {
				return errDropped
			}
			return ctx.Err()
		}
		done = next
		return next.applyFile(root, snapshot.data, snapshot.digest, file)
	})
	switch {
	case err == errDropped:
	case err == context.DeadlineExceeded:
		w.notifyTimeout(key)
	case err != nil:
		refuse(err)
	default:
		w.handled = key
		w.timeoutKey = ""
		for _, path := range done.changed() {
			w.notifyWatchers(path)
		}
	}
}

// lineBreaks are what ends a line in a terminal or a log, each made "; "
var lineBreaks = [...]string{"\r\n", "\n", "\r", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"}

// reloadError is the event of a reload that failed: one line, worded as LoadFile
// words the failure, a validator's lines joined
func reloadError(err error) string {
	text := err.Error()
	line := []byte(EventReloadError + ":")
next:
	for len(text) > 0 {
		for _, end := range lineBreaks {
			if strings.HasPrefix(text, end) {
				line, text = append(line, "; "...), text[len(end):]
				continue next
			}
		}
		line, text = append(line, text[0]), text[1:]
	}
	return string(line)
}

// A timeout is retryable even when the file contents have not changed. Suppress
// repeated notifications for the same observation without suppressing its retry.
func (w *watcher) notifyTimeout(key string) {
	if w.timeoutKey != key {
		w.notifyWatchers(EventReloadTimeout)
		w.timeoutKey = key
	}
}

func closedWatchChannel() <-chan string { ch := make(chan string); close(ch); return ch }

// subscribe adds a subscription whose buffer holds a reload whole: an event for
// each of the Config's paths at most, and the mode's
func (w *watcher) subscribe(paths int) <-chan string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil || len(w.watchers) >= w.opts.MaxWatchers {
		return closedWatchChannel()
	}
	ch := make(chan string, max(WatchChannelBuffer, paths+2))
	w.watcherID++
	w.watchers[w.watcherID] = ch
	return ch
}
func (w *watcher) notifyWatchers(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	for _, ch := range w.watchers {
		select {
		case ch <- path:
		default:
		}
	}
}
func (w *watcher) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cancel()
	w.watching.Store(false)
	for id, ch := range w.watchers {
		close(ch)
		delete(w.watchers, id)
	}
}
