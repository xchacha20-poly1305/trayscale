package sftpmount

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
	"tailscale.com/tailcfg"
)

func TestSanitizeName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{in: "my-laptop", want: "my-laptop"},
		{in: "Alice's MacBook Pro", want: "Alice-s-MacBook-Pro"},
		{in: "foo/../../bar", want: "foo-..-..-bar"},
		{in: "../..", want: "peer"},
		{in: "...", want: "peer"},
		{in: "   ", want: "peer"},
		{in: "", want: "peer"},
		{in: "node_01.tailnet.ts.net.", want: "node_01.tailnet.ts.net"},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			require.Equal(t, tt.want, SanitizeName(tt.in))
		})
	}
}

func TestResolveOpenPath(t *testing.T) {
	mnt := filepath.Join("/run/user/1000/trayscale/sftp", "my-peer")

	tests := []struct {
		name       string
		remoteHome string
		want       string
	}{
		{
			name:       "standard home",
			remoteHome: "/home/alice",
			want:       filepath.Join(mnt, "home", "alice"),
		},
		{
			name:       "root home",
			remoteHome: "/",
			want:       mnt,
		},
		{
			name:       "empty falls back to mountpoint",
			remoteHome: "",
			want:       mnt,
		},
		{
			name:       "relative falls back to mountpoint",
			remoteHome: "home/alice",
			want:       mnt,
		},
		{
			name:       "cleans dot segments",
			remoteHome: "/home/alice/../bob/",
			want:       filepath.Join(mnt, "home", "bob"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ResolveOpenPath(mnt, tt.remoteHome))
		})
	}
}

func TestDefaultBaseDir(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1234")
	require.Equal(t, filepath.Join("/run/user/1234", "trayscale", "sftp"), DefaultBaseDir())

	t.Setenv("XDG_RUNTIME_DIR", "")
	got := DefaultBaseDir()
	require.NotEmpty(t, got)
	require.Equal(t, filepath.Join("trayscale", "sftp"), filepath.Join(filepath.Base(filepath.Dir(got)), filepath.Base(got)))
}

func TestManagerStateAndCallbacks(t *testing.T) {
	manager := NewManager()

	info, ok := manager.Get("node-1")
	require.False(t, ok)
	require.Nil(t, info)

	// Unmounting an unmounted peer is a no-op.
	require.NoError(t, manager.Unmount("node-1"))

	var calls atomic.Int32
	manager.OnChange(func() {
		calls.Add(1)
	})
	manager.OnChange(nil)

	// Simulate an active mount entry to verify Get copy isolation and callback notification.
	entry := &activeMount{
		info: MountInfo{
			PeerID:     tailcfg.StableNodeID("node-1"),
			PeerName:   "devbox",
			User:       "alice",
			MountPoint: "/tmp/mnt/devbox",
			RemoteHome: "/home/alice",
			OpenPath:   "/tmp/mnt/devbox/home/alice",
		},
		done: make(chan struct{}),
	}
	manager.mu.Lock()
	manager.mounts = map[tailcfg.StableNodeID]*activeMount{
		"node-1": entry,
	}
	manager.mu.Unlock()
	manager.notify()

	require.Equal(t, int32(1), calls.Load())

	got, ok := manager.Get("node-1")
	require.True(t, ok)
	require.Equal(t, entry.info, *got)

	// Mutating returned MountInfo must not affect internal manager state.
	got.User = "mutated"
	got2, ok := manager.Get("node-1")
	require.True(t, ok)
	require.Equal(t, "alice", got2.User)
}

func TestManagerMountValidation(t *testing.T) {
	mgr := NewManager()

	_, err := mgr.Mount(t.Context(), nil, "node-1", "devbox", t.TempDir())
	require.Error(t, err)
}

type pipeRWC struct {
	io.Reader
	io.WriteCloser
}

func (p pipeRWC) Close() error {
	return p.WriteCloser.Close()
}

func TestSFTPNodeOperations(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	srv, err := sftp.NewServer(pipeRWC{Reader: c2sR, WriteCloser: s2cW})
	require.NoError(t, err)
	go func() { _ = srv.Serve() }()

	client, err := sftp.NewClientPipe(s2cR, c2sW)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		_ = client.Close()
		_ = srv.Close()
	})

	root := newSFTPRoot(client)
	_ = fs.NewNodeFS(root, nil)

	tmpDir := t.TempDir()
	// Walk from root "/" down to tmpDir via Lookup.
	cur := root
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.ToSlash(tmpDir), "/"), "/") {
		if part == "" {
			continue
		}
		var out fuse.EntryOut
		childInode, errno := cur.Lookup(t.Context(), part, &out)
		require.Equal(t, fs.OK, errno)
		cur.AddChild(part, childInode, false)
		cur = childInode.Operations().(*sftpNode)
	}

	// Mkdir
	var dirOut fuse.EntryOut
	subInode, errno := cur.Mkdir(t.Context(), "sub", 0o755, &dirOut)
	require.Equal(t, fs.OK, errno)
	cur.AddChild("sub", subInode, false)
	subNode := subInode.Operations().(*sftpNode)

	// Create + Write + Flush + Release
	var fileOut fuse.EntryOut
	fileInode, fh, _, errno := subNode.Create(t.Context(), "hello.txt", syscall.O_RDWR|syscall.O_CREAT, 0o644, &fileOut)
	require.Equal(t, fs.OK, errno)
	subNode.AddChild("hello.txt", fileInode, false)
	fileNode := fileInode.Operations().(*sftpNode)

	fw := fh.(fs.FileWriter)
	written, errno := fw.Write(t.Context(), []byte("hello world"), 0)
	require.Equal(t, fs.OK, errno)
	require.Equal(t, uint32(11), written)
	require.Equal(t, fs.OK, fh.(fs.FileFlusher).Flush(t.Context()))
	require.Equal(t, fs.OK, fh.(fs.FileReleaser).Release(t.Context()))

	// Open + Read
	openFH, _, errno := fileNode.Open(t.Context(), syscall.O_RDONLY)
	require.Equal(t, fs.OK, errno)
	buf := make([]byte, 32)
	res, errno := openFH.(fs.FileReader).Read(t.Context(), buf, 0)
	require.Equal(t, fs.OK, errno)
	data, status := res.Bytes(buf)
	require.Equal(t, fuse.OK, status)
	require.Equal(t, "hello world", string(data))
	require.Equal(t, fs.OK, openFH.(fs.FileReleaser).Release(t.Context()))

	// Setattr truncate + chmod
	var attrOut fuse.AttrOut
	setIn := &fuse.SetAttrIn{}
	setIn.Valid = fuse.FATTR_SIZE | fuse.FATTR_MODE
	setIn.Size = 5
	setIn.Mode = 0o600
	require.Equal(t, fs.OK, fileNode.Setattr(t.Context(), nil, setIn, &attrOut))
	require.Equal(t, uint64(5), attrOut.Size)

	// Symlink + Readlink
	var linkOut fuse.EntryOut
	linkInode, errno := subNode.Symlink(t.Context(), "hello.txt", "link.txt", &linkOut)
	require.Equal(t, fs.OK, errno)
	subNode.AddChild("link.txt", linkInode, false)
	linkTarget, errno := linkInode.Operations().(*sftpNode).Readlink(t.Context())
	require.Equal(t, fs.OK, errno)
	require.Equal(t, "hello.txt", string(linkTarget))

	// Readdir
	ds, errno := subNode.Readdir(t.Context())
	require.Equal(t, fs.OK, errno)
	var names []string
	for ds.HasNext() {
		de, errno := ds.Next()
		require.Equal(t, fs.OK, errno)
		names = append(names, de.Name)
	}
	ds.Close()
	require.Equal(t, []string{"hello.txt", "link.txt"}, names)

	// Rename
	require.Equal(t, fs.OK, subNode.Rename(t.Context(), "hello.txt", subNode, "renamed.txt", 0))
	_, err = os.Stat(filepath.Join(tmpDir, "sub", "renamed.txt"))
	require.NoError(t, err)

	// Unlink + Rmdir
	require.Equal(t, fs.OK, subNode.Unlink(t.Context(), "link.txt"))
	require.Equal(t, fs.OK, subNode.Unlink(t.Context(), "renamed.txt"))
	require.Equal(t, fs.OK, cur.Rmdir(t.Context(), "sub"))
}

func newTestSFTPRoot(t *testing.T) *sftpNode {
	t.Helper()

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	srv, err := sftp.NewServer(pipeRWC{Reader: c2sR, WriteCloser: s2cW})
	require.NoError(t, err)
	go func() { _ = srv.Serve() }()

	client, err := sftp.NewClientPipe(s2cR, c2sW)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		_ = client.Close()
		_ = srv.Close()
	})

	root := newSFTPRoot(client)
	_ = fs.NewNodeFS(root, nil)
	return root
}

func walkSFTPNode(t *testing.T, root *sftpNode, targetDir string) *sftpNode {
	t.Helper()

	cur := root
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.ToSlash(targetDir), "/"), "/") {
		if part == "" {
			continue
		}
		var out fuse.EntryOut
		childInode, errno := cur.Lookup(t.Context(), part, &out)
		require.Equal(t, fs.OK, errno)
		cur.AddChild(part, childInode, false)
		cur = childInode.Operations().(*sftpNode)
	}
	return cur
}

func TestSFTPCacheAndInvalidation(t *testing.T) {
	root := newTestSFTPRoot(t)
	tmpDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "alpha.txt"), []byte("hello"), 0o644))

	dirNode := walkSFTPNode(t, root, tmpDir)
	dirPath := dirNode.remotePath()
	alphaPath := path.Join(dirPath, "alpha.txt")

	// Readdir populates both dirCache and attrCache for every entry.
	ds, errno := dirNode.Readdir(t.Context())
	require.Equal(t, fs.OK, errno)
	ds.Close()

	_, hasDir := root.fsData.getCachedDir(dirPath)
	require.True(t, hasDir)
	ca, hasAlpha := root.fsData.getCachedAttr(alphaPath)
	require.True(t, hasAlpha)
	require.False(t, ca.missing)
	require.Equal(t, int64(5), ca.fileInfo.Size())

	// Mutate backing storage behind SFTP's back to prove Lookup and Getattr serve from cache.
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, ".hidden"), []byte("secret"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "alpha.txt"), []byte("hello-longer"), 0o644))

	// Non-existent entry (.hidden) is rejected via dirCache in 0 RTT.
	var hiddenOut fuse.EntryOut
	_, errno = dirNode.Lookup(t.Context(), ".hidden", &hiddenOut)
	require.Equal(t, syscall.ENOENT, errno)

	// Existing entry Lookup hits attrCache (still sees cached size 5).
	var alphaOut fuse.EntryOut
	alphaInode, errno := dirNode.Lookup(t.Context(), "alpha.txt", &alphaOut)
	require.Equal(t, fs.OK, errno)
	require.Equal(t, uint64(5), alphaOut.Size)
	dirNode.AddChild("alpha.txt", alphaInode, false)
	alphaNode := alphaInode.Operations().(*sftpNode)

	// Getattr (without file handle) hits attrCache.
	var attrOut fuse.AttrOut
	require.Equal(t, fs.OK, alphaNode.Getattr(t.Context(), nil, &attrOut))
	require.Equal(t, uint64(5), attrOut.Size)

	// Open read-only returns FOPEN_KEEP_CACHE, and handle Getattr hits attrCache when clean.
	roFH, openFlags, errno := alphaNode.Open(t.Context(), syscall.O_RDONLY)
	require.Equal(t, fs.OK, errno)
	require.Equal(t, uint32(fuse.FOPEN_KEEP_CACHE), openFlags)
	var fhAttrOut fuse.AttrOut
	require.Equal(t, fs.OK, alphaNode.Getattr(t.Context(), roFH, &fhAttrOut))
	require.Equal(t, uint64(5), fhAttrOut.Size)
	require.Equal(t, fs.OK, roFH.(fs.FileReleaser).Release(t.Context()))

	// Create invalidates dirCache and populates attrCache for the created file.
	var createdOut fuse.EntryOut
	createdInode, createFH, _, errno := dirNode.Create(t.Context(), "beta.txt", syscall.O_RDWR|syscall.O_CREAT, 0o644, &createdOut)
	require.Equal(t, fs.OK, errno)
	dirNode.AddChild("beta.txt", createdInode, false)
	createdNode := createdInode.Operations().(*sftpNode)

	_, hasDir = root.fsData.getCachedDir(dirPath)
	require.False(t, hasDir)
	betaPath := path.Join(dirPath, "beta.txt")
	_, hasBeta := root.fsData.getCachedAttr(betaPath)
	require.True(t, hasBeta)

	// Write marks handle dirty and invalidates attrCache + parent dirCache.
	_, errno = createFH.(fs.FileWriter).Write(t.Context(), []byte("updated-data"), 0)
	require.Equal(t, fs.OK, errno)
	_, hasBeta = root.fsData.getCachedAttr(betaPath)
	require.False(t, hasBeta)

	// Handle Getattr refreshes from server when dirty.
	require.Equal(t, fs.OK, createdNode.Getattr(t.Context(), createFH, &fhAttrOut))
	require.Equal(t, uint64(12), fhAttrOut.Size)
	require.Equal(t, fs.OK, createFH.(fs.FileReleaser).Release(t.Context()))
	// Release of dirty handle invalidates attrCache so next Getattr/Lookup stays fresh.
	_, hasBeta = root.fsData.getCachedAttr(betaPath)
	require.False(t, hasBeta)

	// Setattr invalidates parent dirCache and updates attrCache with refreshed FileInfo.
	ds, errno = dirNode.Readdir(t.Context())
	require.Equal(t, fs.OK, errno)
	ds.Close()
	setIn := &fuse.SetAttrIn{}
	setIn.Valid = fuse.FATTR_SIZE
	setIn.Size = 4
	require.Equal(t, fs.OK, createdNode.Setattr(t.Context(), nil, setIn, &attrOut))
	require.Equal(t, uint64(4), attrOut.Size)
	_, hasDir = root.fsData.getCachedDir(dirPath)
	require.False(t, hasDir)
	ca, hasBeta = root.fsData.getCachedAttr(betaPath)
	require.True(t, hasBeta)
	require.Equal(t, int64(4), ca.fileInfo.Size())

	// Rename invalidates old/new paths and parent dirCache.
	ds, errno = dirNode.Readdir(t.Context())
	require.Equal(t, fs.OK, errno)
	ds.Close()
	require.Equal(t, fs.OK, dirNode.Rename(t.Context(), "beta.txt", dirNode, "gamma.txt", 0))
	_, hasDir = root.fsData.getCachedDir(dirPath)
	require.False(t, hasDir)
	_, hasBeta = root.fsData.getCachedAttr(betaPath)
	require.False(t, hasBeta)

	// Unlink invalidates parent dirCache and child attrCache.
	ds, errno = dirNode.Readdir(t.Context())
	require.Equal(t, fs.OK, errno)
	ds.Close()
	require.Equal(t, fs.OK, dirNode.Unlink(t.Context(), "gamma.txt"))
	_, hasDir = root.fsData.getCachedDir(dirPath)
	require.False(t, hasDir)
	_, hasGamma := root.fsData.getCachedAttr(path.Join(dirPath, "gamma.txt"))
	require.False(t, hasGamma)
}

func TestUnmountAllDoesNotBlockOnWedgedMount(t *testing.T) {
	mgr := NewManager()

	// Create two simulated wedged mounts whose done channels never close.
	mgr.mu.Lock()
	mgr.mounts = map[tailcfg.StableNodeID]*activeMount{
		"node-wedged-1": {
			info: MountInfo{
				PeerID:     "node-wedged-1",
				MountPoint: filepath.Join(t.TempDir(), "mnt1"),
			},
			done: make(chan struct{}),
		},
		"node-wedged-2": {
			info: MountInfo{
				PeerID:     "node-wedged-2",
				MountPoint: filepath.Join(t.TempDir(), "mnt2"),
			},
			done: make(chan struct{}),
		},
	}
	mgr.mu.Unlock()

	start := time.Now()
	mgr.UnmountAll()
	elapsed := time.Since(start)

	require.Less(t, elapsed, 3*time.Second, "UnmountAll blocked too long on wedged mounts")
	_, ok1 := mgr.Get("node-wedged-1")
	_, ok2 := mgr.Get("node-wedged-2")
	require.False(t, ok1)
	require.False(t, ok2)
}
