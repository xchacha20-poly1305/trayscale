package sftpmount

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"deedles.dev/trayscale/internal/tailssh"
	"github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
	"github.com/pkg/sftp"
	"tailscale.com/tailcfg"
)

const (
	cacheTTL           = 5 * time.Second
	unmountCmdTimeout  = 2 * time.Second
	unmountWaitTimeout = 3 * time.Second
	unmountAllTimeout  = 2 * time.Second
	shutdownTimeout    = 500 * time.Millisecond
)

// MountInfo describes an active SFTP FUSE mount for a peer.
type MountInfo struct {
	PeerID     tailcfg.StableNodeID
	PeerName   string
	User       string
	MountPoint string
	RemoteHome string
	OpenPath   string
}

type activeMount struct {
	info       MountInfo
	server     *fuse.Server
	sftpClient *sftp.Client
	done       chan struct{}
	closeOnce  sync.Once
}

func (a *activeMount) closeSFTP() {
	a.closeOnce.Do(func() {
		if a.sftpClient != nil {
			_ = a.sftpClient.Close()
		}
	})
}

// Manager tracks active in-process SFTP FUSE mounts keyed by peer StableNodeID.
// The zero value is ready for use.
type Manager struct {
	mu        sync.Mutex
	mounts    map[tailcfg.StableNodeID]*activeMount
	listeners []func()
}

// NewManager returns a new Manager.
func NewManager() *Manager {
	return &Manager{}
}

// OnChange registers a callback invoked whenever active mounts change.
func (m *Manager) OnChange(fn func()) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	m.listeners = append(m.listeners, fn)
	m.mu.Unlock()
}

// Get returns a snapshot of the active mount info for peerID, if mounted.
func (m *Manager) Get(peerID tailcfg.StableNodeID) (*MountInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.mounts[peerID]
	if !ok {
		return nil, false
	}
	infoCopy := entry.info
	return &infoCopy, true
}

// Mount starts an SFTP FUSE mount of the remote root "/" for peerID using client.
// If baseDir is empty, DefaultBaseDir() is used.
func (m *Manager) Mount(ctx context.Context, client *tailssh.Client, peerID tailcfg.StableNodeID, peerName, baseDir string) (*MountInfo, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if client == nil || client.SSHClient() == nil {
		return nil, errors.New("sftpmount: SSH client is nil")
	}
	if peerID == "" {
		return nil, errors.New("sftpmount: peer ID is empty")
	}

	if existing, ok := m.Get(peerID); ok {
		return existing, nil
	}

	if baseDir == "" {
		baseDir = DefaultBaseDir()
	}

	safeName := SanitizeName(peerName)
	if safeName == "peer" {
		safeName = SanitizeName(string(peerID))
	}
	mountPoint := filepath.Join(baseDir, safeName)
	if err := os.MkdirAll(mountPoint, 0o700); err != nil {
		_ = lazyUnmount(mountPoint)
		if retryErr := os.MkdirAll(mountPoint, 0o700); retryErr != nil {
			return nil, fmt.Errorf("sftpmount: create mountpoint %s: %w", mountPoint, retryErr)
		}
	}

	sftpClient, err := sftp.NewClient(
		client.SSHClient(),
		sftp.UseConcurrentReads(true),
		sftp.UseConcurrentWrites(true),
	)
	if err != nil {
		_ = os.Remove(mountPoint)
		return nil, fmt.Errorf("sftpmount: open sftp subsystem: %w", err)
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = sftpClient.Close()
		_ = os.Remove(mountPoint)
		return nil, ctxErr
	}

	remoteHome, homeErr := sftpClient.Getwd()
	if homeErr != nil || !strings.HasPrefix(remoteHome, "/") {
		remoteHome = ""
	} else {
		remoteHome = path.Clean(remoteHome)
	}

	user := client.Target().User
	fsName := safeName
	if user != "" {
		fsName = SanitizeName(user) + "@" + safeName
	}

	ttl := cacheTTL
	options := &fs.Options{
		Name:            "trayscale-sftp",
		FsName:          fsName,
		DisableXAttrs:   true,
		MaxBackground:   64,
		EntryTimeout:    &ttl,
		AttrTimeout:     &ttl,
		NegativeTimeout: &ttl,
	}

	server, err := fs.Mount(mountPoint, newSFTPRoot(sftpClient), options)
	if err != nil {
		_ = sftpClient.Close()
		_ = os.Remove(mountPoint)
		return nil, fmt.Errorf("sftpmount: fuse mount %s: %w", mountPoint, err)
	}

	info := MountInfo{
		PeerID:     peerID,
		PeerName:   peerName,
		User:       user,
		MountPoint: mountPoint,
		RemoteHome: remoteHome,
		OpenPath:   ResolveOpenPath(mountPoint, remoteHome),
	}
	entry := &activeMount{
		info:       info,
		server:     server,
		sftpClient: sftpClient,
		done:       make(chan struct{}),
	}

	m.mu.Lock()
	if m.mounts == nil {
		m.mounts = make(map[tailcfg.StableNodeID]*activeMount)
	}
	if prev, exists := m.mounts[peerID]; exists {
		infoCopy := prev.info
		m.mu.Unlock()
		_ = server.Unmount()
		server.Wait()
		_ = sftpClient.Close()
		return &infoCopy, nil
	}
	m.mounts[peerID] = entry
	m.mu.Unlock()

	go m.watchMount(peerID, entry)
	m.notify()

	infoCopy := info
	return &infoCopy, nil
}

func (m *Manager) watchMount(peerID tailcfg.StableNodeID, entry *activeMount) {
	entry.server.Wait()
	entry.closeSFTP()
	_ = os.Remove(entry.info.MountPoint)

	m.removeEntry(peerID, entry)

	close(entry.done)
}

func (m *Manager) removeEntry(peerID tailcfg.StableNodeID, entry *activeMount) {
	m.mu.Lock()
	removed := false
	if cur, loaded := m.mounts[peerID]; loaded && cur == entry {
		delete(m.mounts, peerID)
		removed = true
	}
	m.mu.Unlock()

	if removed {
		m.notify()
	}
}

func lazyUnmount(mountPoint string) error {
	return lazyUnmountWithTimeout(mountPoint, unmountCmdTimeout)
}

func lazyUnmountWithTimeout(mountPoint string, timeout time.Duration) error {
	if mountPoint == "" || timeout <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmds := [][]string{
		{"fusermount3", "-u", "-z", mountPoint},
		{"fusermount", "-u", "-z", mountPoint},
		{"umount", "-l", mountPoint},
	}
	var lastErr error
	for _, args := range cmds {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		if out, err := cmd.CombinedOutput(); err == nil {
			return nil
		} else {
			lastErr = fmt.Errorf("%s: %w (%s)", args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return lastErr
}

func unmountServer(server *fuse.Server, timeout time.Duration) error {
	if server == nil {
		return nil
	}
	if timeout <= 0 {
		return context.DeadlineExceeded
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Unmount()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-errCh:
		return err
	case <-timer.C:
		return context.DeadlineExceeded
	}
}

func shutdownServer(server *fuse.Server, timeout time.Duration) {
	if server == nil || timeout <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = server.Shutdown(ctx)
}

func unmountEntry(entry *activeMount, unmountTimeout, lazyTimeout time.Duration) error {
	go entry.closeSFTP()

	if entry.server == nil {
		return nil
	}

	err := unmountServer(entry.server, unmountTimeout)
	if err != nil {
		if lazyErr := lazyUnmountWithTimeout(entry.info.MountPoint, lazyTimeout); lazyErr == nil {
			err = nil
		}
		shutdownServer(entry.server, min(shutdownTimeout, lazyTimeout))
	}
	return err
}

// Unmount cleanly unmounts the FUSE filesystem for peerID and removes its
// empty mountpoint directory.
func (m *Manager) Unmount(peerID tailcfg.StableNodeID) error {
	m.mu.Lock()
	entry, loaded := m.mounts[peerID]
	m.mu.Unlock()
	if !loaded {
		return nil
	}

	unmountErr := unmountEntry(entry, unmountCmdTimeout, unmountCmdTimeout)

	if entry.done != nil {
		timer := time.NewTimer(unmountWaitTimeout)
		defer timer.Stop()
		select {
		case <-entry.done:
			return nil
		case <-timer.C:
			if entry.server != nil {
				shutdownServer(entry.server, shutdownTimeout)
			}
		}
	}

	m.removeEntry(peerID, entry)
	if unmountErr != nil {
		return fmt.Errorf("sftpmount: unmount %s: %w", entry.info.MountPoint, unmountErr)
	}
	return nil
}

// UnmountAll unmounts all active FUSE mounts managed by m.
func (m *Manager) UnmountAll() {
	m.mu.Lock()
	entries := make([]*activeMount, 0, len(m.mounts))
	for id, entry := range m.mounts {
		entries = append(entries, entry)
		delete(m.mounts, id)
	}
	m.mu.Unlock()

	if len(entries) == 0 {
		return
	}

	deadline := time.Now().Add(unmountAllTimeout)
	var wg sync.WaitGroup
	for _, entry := range entries {
		wg.Go(func() {
			rem := time.Until(deadline)
			if rem <= 0 {
				go entry.closeSFTP()
				return
			}
			_ = unmountEntry(entry, min(rem, time.Second), time.Until(deadline))

			if entry.done == nil {
				return
			}
			rem = time.Until(deadline)
			if rem <= 0 {
				return
			}
			timer := time.NewTimer(rem)
			defer timer.Stop()
			select {
			case <-entry.done:
			case <-timer.C:
			}
		})
	}

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	rem := time.Until(deadline)
	if rem > 0 {
		timer := time.NewTimer(rem)
		defer timer.Stop()
		select {
		case <-doneCh:
		case <-timer.C:
		}
	}
}

func (m *Manager) notify() {
	m.mu.Lock()
	listeners := make([]func(), len(m.listeners))
	copy(listeners, m.listeners)
	m.mu.Unlock()

	for _, fn := range listeners {
		fn()
	}
}

// DefaultBaseDir returns the default parent directory for SFTP mountpoints.
func DefaultBaseDir() string {
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		return filepath.Join(runtimeDir, "trayscale", "sftp")
	}
	return filepath.Join(os.TempDir(), "trayscale", "sftp")
}

// SanitizeName converts a peer name into a single safe directory name component.
func SanitizeName(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "peer"
	}

	var builder strings.Builder
	builder.Grow(len(trimmed))
	lastDash := false
	for _, r := range trimmed {
		safe := unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-'
		if safe {
			builder.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			builder.WriteByte('-')
			lastDash = true
		}
	}

	cleaned := strings.Trim(builder.String(), ".-")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "peer"
	}
	return cleaned
}

// ResolveOpenPath returns the local path under mountPoint corresponding to
// remoteHome, falling back to mountPoint when remoteHome is empty or relative.
func ResolveOpenPath(mountPoint, remoteHome string) string {
	if remoteHome == "" || !strings.HasPrefix(remoteHome, "/") {
		return mountPoint
	}
	cleaned := path.Clean(remoteHome)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return mountPoint
	}
	return filepath.Join(mountPoint, filepath.FromSlash(rel))
}
