package management

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

type trackedFile struct {
	path   string
	id     string
	epoch  uint64
	shared bool
	info   os.FileInfo
	first  time.Time
	due    time.Time
	index  int
}

type fileQueue []*trackedFile

func (q fileQueue) Len() int           { return len(q) }
func (q fileQueue) Less(i, j int) bool { return q[i].due.Before(q[j].due) }
func (q fileQueue) Swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}
func (q *fileQueue) Push(value any) {
	file := value.(*trackedFile)
	file.index = len(*q)
	*q = append(*q, file)
}
func (q *fileQueue) Pop() any {
	last := len(*q) - 1
	file := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	file.index = -1
	return file
}

// One entry per physical source, even when a plugin produces multiple credentials.
// Registration hooks enqueue only IDs so that token data is never retained here.
type fileRetention struct {
	coreauth.NoopHook
	mu       sync.Mutex
	dir      string
	lifetime time.Duration
	files    map[string]*trackedFile
	queue    fileQueue
	pending  map[string]time.Time
	reload   bool
	wake     chan struct{}
}

// StartFileRetention starts tracking local files for the lifetime of the HTTP server.
func (h *Handler) StartFileRetention() func() {
	if _, local := h.tokenStore.(*sdkAuth.FileTokenStore); !local || h.authManager == nil || h.authManager.HomeEnabled() {
		return func() {}
	}
	r := &h.retention
	r.mu.Lock()
	r.reload = false
	r.wake = make(chan struct{}, 1)
	r.pending = make(map[string]time.Time)
	r.mu.Unlock()
	unsubscribe := h.authManager.AddHook(r)
	r.configure(h)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		r.run(h, stop)
	}()
	return func() {
		unsubscribe()
		close(stop)
		<-done
		r.mu.Lock()
		r.pending = nil
		r.wake = nil
		r.files = nil
		r.queue = nil
		r.mu.Unlock()
	}
}

func (r *fileRetention) OnAuthRegistered(_ context.Context, auth *coreauth.Auth) {
	if auth == nil || auth.AuthSourceKind() != coreauth.AuthSourceFile {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		return
	}
	if _, queued := r.pending[auth.ID]; !queued {
		r.pending[auth.ID] = time.Now()
		r.signal()
	}
}

func (r *fileRetention) OnAuthUpdated(ctx context.Context, auth *coreauth.Auth) {
	r.OnAuthRegistered(ctx, auth)
}

func (r *fileRetention) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *fileRetention) configChanged() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reload = true
	r.signal()
}

func (r *fileRetention) configure(h *Handler) {
	cfg := h.configSnapshot()
	if cfg == nil {
		return
	}
	dir := resolvedV8SynthesisAuthDir(cfg)
	r.mu.Lock()
	reset := r.files == nil || r.dir != dir
	if reset {
		r.dir = dir
		r.files = make(map[string]*trackedFile)
		r.queue = nil
	}
	r.lifetime = time.Duration(cfg.AuthFileRetentionSeconds) * time.Second
	if cfg.Home.Enabled {
		r.lifetime = 0
	}
	for _, file := range r.files {
		file.due = file.first.Add(r.lifetime)
	}
	heap.Init(&r.queue)
	r.mu.Unlock()
	if reset {
		now := time.Now()
		for _, auth := range h.authManager.List() {
			r.observe(auth, now)
		}
	}
}

func (r *fileRetention) run(h *Handler, stop <-chan struct{}) {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		r.mu.Lock()
		var tick <-chan time.Time
		if !r.reload && r.lifetime > 0 && len(r.queue) > 0 {
			timer.Reset(time.Until(r.queue[0].due))
			tick = timer.C
		} else {
			timer.Stop()
		}
		r.mu.Unlock()
		select {
		case <-stop:
			return
		case <-r.wake:
			r.mu.Lock()
			pending, reload := r.pending, r.reload
			r.pending = make(map[string]time.Time)
			r.reload = false
			r.mu.Unlock()
			if reload {
				r.configure(h)
			}
			for id, at := range pending {
				if auth, ok := h.authManager.GetByID(id); ok {
					r.observe(auth, at)
				}
			}
		case now := <-tick:
			r.expire(h, now)
		}
	}
}

func retentionKey(path string) string {
	return fmt.Sprintf("auth:first-seen:%x", sha256.Sum256([]byte(path)))
}

// Keep the timestamp outside the credential JSON. The saved file version prevents
// an unrelated replacement made while the server was stopped inheriting its age.
func saveFirstSeen(path string, info os.FileInfo, first time.Time, restore bool) time.Time {
	client, _, err := kvstore.CurrentKVClient()
	if err != nil {
		log.WithError(err).Warn("cannot access auth file retention store")
		return first
	}
	if client == nil {
		return first
	}
	ctx := context.Background()
	key := retentionKey(path)
	if restore {
		data, found, errRead := client.KVGet(ctx, key)
		if errRead != nil {
			log.WithError(errRead).Warn("cannot restore auth file registration time")
			return first
		}
		if found {
			var seen, modified, size int64
			if _, errParse := fmt.Sscan(string(data), &seen, &modified, &size); errParse == nil && seen > 0 && modified == info.ModTime().UnixNano() && size == info.Size() {
				return time.Unix(0, seen)
			}
		}
	}
	data := fmt.Appendf(nil, "%d %d %d", first.UnixNano(), info.ModTime().UnixNano(), info.Size())
	if _, errSet := client.KVSet(ctx, key, data, kvstore.KVSetOptions{}); errSet != nil {
		log.WithError(errSet).Warn("cannot persist auth file registration time")
	}
	return first
}

func (r *fileRetention) observe(auth *coreauth.Auth, now time.Time) {
	if auth == nil || auth.AuthSourceKind() != coreauth.AuthSourceFile {
		return
	}
	path, err := filepath.Abs(auth.Attributes[coreauth.AttributePath])
	if err != nil || auth.Attributes[coreauth.AttributePath] == "" || !strings.EqualFold(filepath.Ext(path), ".json") {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if filepath.Dir(path) != r.dir || isUnsafeAuthFileName(filepath.Base(path)) {
		return
	}
	info, errStat := os.Lstat(path)
	if errStat != nil || !info.Mode().IsRegular() {
		return
	}
	if file := r.files[path]; file != nil {
		file.shared = file.shared || file.id != auth.ID
		if file.id == auth.ID && file.epoch != auth.RegistrationEpoch && !os.SameFile(file.info, info) {
			file.first = now
			file.due = now.Add(r.lifetime)
			heap.Fix(&r.queue, file.index)
		} else if file.matches(info) && auth.RegistrationEpoch == file.epoch && file.id == auth.ID {
			return
		}
		file.info, file.id, file.epoch = info, auth.ID, auth.RegistrationEpoch
		saveFirstSeen(path, info, file.first, false)
		return
	}
	first := saveFirstSeen(path, info, now, true)
	file := &trackedFile{path: path, id: auth.ID, epoch: auth.RegistrationEpoch, info: info, first: first, due: first.Add(r.lifetime)}
	r.files[path] = file
	heap.Push(&r.queue, file)
}

func (r *fileRetention) times(path string) (time.Time, time.Time) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return time.Time{}, time.Time{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if file := r.files[abs]; file != nil {
		if r.lifetime > 0 {
			return file.first, file.first.Add(r.lifetime)
		}
		return file.first, time.Time{}
	}
	return time.Time{}, time.Time{}
}

func (r *fileRetention) forget(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if file := r.files[path]; file != nil {
		delete(r.pending, file.id)
		r.remove(file)
		r.signal()
	}
}

func (r *fileRetention) remove(file *trackedFile) {
	heap.Remove(&r.queue, file.index)
	delete(r.files, file.path)
	if client, _, _ := kvstore.CurrentKVClient(); client != nil {
		if _, err := client.KVDel(context.Background(), retentionKey(file.path)); err != nil {
			log.WithError(err).Warn("cannot clear auth file registration time")
		}
	}
}

func (file *trackedFile) matches(info os.FileInfo) bool {
	return info.Mode().IsRegular() && os.SameFile(file.info, info) &&
		file.info.ModTime().Equal(info.ModTime()) && file.info.Size() == info.Size()
}

// Serialize with v8 uploads and the manager's per-credential refresh/persist gate.
// A stale timer must never remove a replacement or a credential from another store.
func (r *fileRetention) expire(h *Handler, now time.Time) {
	r.mu.Lock()
	if r.reload || len(r.queue) == 0 || r.lifetime <= 0 || r.queue[0].due.After(now) {
		r.mu.Unlock()
		return
	}
	file := r.queue[0]
	r.mu.Unlock()

	ctx := context.WithValue(context.Background(), siwcFileMutationKey{}, true)
	release := h.beginSIWCFileMutation(ctx, file.path)
	defer release()
	var err error
	removed := h.authManager.RemoveIf(coreauth.WithSkipPersist(ctx), file.id, func(auth *coreauth.Auth) bool {
		if auth == nil || auth.AuthSourceKind() != coreauth.AuthSourceFile || auth.RegistrationEpoch != file.epoch ||
			!h.authMatchesV8SourcePath(auth, file.path, "") {
			r.forget(file.path)
			return false
		}
		var deleted bool
		remove := func() error {
			var errUnlink error
			deleted, errUnlink = r.unlink(h, file)
			return errUnlink
		}
		if strings.EqualFold(auth.Provider, "codex") {
			err = codex.WithFileLock(file.path, remove)
		} else {
			err = remove()
		}
		return deleted
	})
	if removed {
		registry.GetGlobalRegistry().UnregisterClient(file.id)
		if file.shared {
			h.reconcileRemovedV8SourceAuths(ctx, file.path, "", "")
		}
	}
	if err != nil {
		log.WithError(err).Warn("failed to expire auth file; retrying")
		r.mu.Lock()
		if r.files[file.path] == file {
			file.due = now.Add(5 * time.Second)
			heap.Fix(&r.queue, file.index)
		}
		r.mu.Unlock()
	}
}

func (r *fileRetention) unlink(h *Handler, file *trackedFile) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reload || r.files[file.path] != file {
		return false, nil
	}
	cfg := h.cfg
	if cfg == nil || cfg.Home.Enabled || resolvedV8SynthesisAuthDir(cfg) != r.dir ||
		cfg.AuthFileRetentionSeconds <= 0 || time.Duration(cfg.AuthFileRetentionSeconds)*time.Second != r.lifetime {
		r.reload = true
		r.signal()
		return false, nil
	}
	info, err := os.Lstat(file.path)
	if os.IsNotExist(err) {
		r.remove(file)
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !file.matches(info) {
		// A refresh may have replaced the physical file before its notification.
		// Give the watcher a chance to publish the new snapshot first.
		if _, pending := r.pending[file.id]; pending {
			file.due = time.Now().Add(time.Millisecond)
			heap.Fix(&r.queue, file.index)
		} else {
			r.remove(file)
		}
		return false, nil
	}
	if errRemove := os.Remove(file.path); errRemove != nil {
		return false, errRemove
	}
	r.remove(file)
	return true, nil
}
