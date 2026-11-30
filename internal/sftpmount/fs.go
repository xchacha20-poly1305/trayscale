package sftpmount

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v3/fs"
	"github.com/hanwen/go-fuse/v3/fuse"
	"github.com/pkg/sftp"
)

const (
	renameNoReplace uint32 = 1 << 0
	renameExchange  uint32 = 1 << 1
	statfsCacheTTL         = 15 * time.Second
)

type cachedDir struct {
	entries []fuse.DirEntry
	names   map[string]struct{}
	expires time.Time
}

type cachedAttr struct {
	fileInfo os.FileInfo
	missing  bool
	expires  time.Time
}

type cachedLink struct {
	target  string
	expires time.Time
}

type cachedStatfs struct {
	out     fuse.StatfsOut
	valid   bool
	expires time.Time
}

type sftpFS struct {
	client     *sftp.Client
	root       *sftpNode
	defaultUID uint32
	defaultGID uint32

	cacheMu       sync.RWMutex
	dirCache      map[string]cachedDir
	attrCache     map[string]cachedAttr
	readlinkCache map[string]cachedLink
	statfsCache   cachedStatfs
}

type sftpNode struct {
	fs.Inode
	fsData *sftpFS
}

type sftpFileHandle struct {
	client    *sftp.Client
	fsData    *sftpFS
	path      string
	file      *sftp.File
	dirty     atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

var (
	_ fs.NodeGetattrer  = (*sftpNode)(nil)
	_ fs.NodeLookuper   = (*sftpNode)(nil)
	_ fs.NodeReaddirer  = (*sftpNode)(nil)
	_ fs.NodeOpener     = (*sftpNode)(nil)
	_ fs.NodeCreater    = (*sftpNode)(nil)
	_ fs.NodeMkdirer    = (*sftpNode)(nil)
	_ fs.NodeUnlinker   = (*sftpNode)(nil)
	_ fs.NodeRmdirer    = (*sftpNode)(nil)
	_ fs.NodeRenamer    = (*sftpNode)(nil)
	_ fs.NodeSetattrer  = (*sftpNode)(nil)
	_ fs.NodeReadlinker = (*sftpNode)(nil)
	_ fs.NodeSymlinker  = (*sftpNode)(nil)
	_ fs.NodeStatfser   = (*sftpNode)(nil)

	_ fs.FileReader    = (*sftpFileHandle)(nil)
	_ fs.FileWriter    = (*sftpFileHandle)(nil)
	_ fs.FileFlusher   = (*sftpFileHandle)(nil)
	_ fs.FileFsyncer   = (*sftpFileHandle)(nil)
	_ fs.FileReleaser  = (*sftpFileHandle)(nil)
	_ fs.FileGetattrer = (*sftpFileHandle)(nil)
	_ fs.FileSetattrer = (*sftpFileHandle)(nil)
)

func newSFTPRoot(client *sftp.Client) *sftpNode {
	fsData := &sftpFS{
		client:        client,
		defaultUID:    uint32(os.Getuid()),
		defaultGID:    uint32(os.Getgid()),
		dirCache:      make(map[string]cachedDir),
		attrCache:     make(map[string]cachedAttr),
		readlinkCache: make(map[string]cachedLink),
	}
	root := &sftpNode{fsData: fsData}
	fsData.root = root
	return root
}

func (f *sftpFS) getCachedDir(dir string) (cachedDir, bool) {
	f.cacheMu.RLock()
	cd, loaded := f.dirCache[dir]
	f.cacheMu.RUnlock()
	if loaded && time.Now().Before(cd.expires) {
		return cd, true
	}
	return cachedDir{}, false
}

func (f *sftpFS) setCachedDir(dir string, infos []os.FileInfo) []fuse.DirEntry {
	entries := make([]fuse.DirEntry, 0, len(infos))
	names := make(map[string]struct{}, len(infos))
	for _, info := range infos {
		name := info.Name()
		entries = append(entries, fuse.DirEntry{
			Name: name,
			Mode: fileModeToPOSIX(info.Mode()),
		})
		names[name] = struct{}{}
	}

	expires := time.Now().Add(cacheTTL)
	f.cacheMu.Lock()
	f.dirCache[dir] = cachedDir{
		entries: entries,
		names:   names,
		expires: expires,
	}
	for _, info := range infos {
		name := info.Name()
		if name == "." || name == ".." {
			continue
		}
		f.attrCache[path.Join(dir, name)] = cachedAttr{
			fileInfo: info,
			expires:  expires,
		}
	}
	f.cacheMu.Unlock()
	return entries
}

func (f *sftpFS) getCachedAttr(path string) (cachedAttr, bool) {
	f.cacheMu.RLock()
	attr, loaded := f.attrCache[path]
	f.cacheMu.RUnlock()
	if loaded && time.Now().Before(attr.expires) {
		return attr, true
	}
	return cachedAttr{}, false
}

func (f *sftpFS) lookupCache(parent, child, name string) (ca cachedAttr, hasAttr, missingFromDir bool) {
	now := time.Now()
	f.cacheMu.RLock()
	if entry, loaded := f.attrCache[child]; loaded && now.Before(entry.expires) {
		f.cacheMu.RUnlock()
		return entry, true, false
	}
	if cache, loaded := f.dirCache[parent]; loaded && now.Before(cache.expires) {
		if _, exists := cache.names[name]; !exists {
			f.cacheMu.RUnlock()
			return cachedAttr{}, false, true
		}
	}
	f.cacheMu.RUnlock()
	return cachedAttr{}, false, false
}

func (f *sftpFS) setCachedAttr(path string, info os.FileInfo) {
	f.cacheMu.Lock()
	f.attrCache[path] = cachedAttr{
		fileInfo: info,
		expires:  time.Now().Add(cacheTTL),
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) setCachedMissing(path string) {
	f.cacheMu.Lock()
	f.attrCache[path] = cachedAttr{
		missing: true,
		expires: time.Now().Add(cacheTTL),
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) getCachedReadlink(path string) (string, bool) {
	f.cacheMu.RLock()
	link, loaded := f.readlinkCache[path]
	f.cacheMu.RUnlock()
	if loaded && time.Now().Before(link.expires) {
		return link.target, true
	}
	return "", false
}

func (f *sftpFS) setCachedReadlink(path, target string) {
	f.cacheMu.Lock()
	f.readlinkCache[path] = cachedLink{
		target:  target,
		expires: time.Now().Add(cacheTTL),
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) getCachedStatfs() (fuse.StatfsOut, bool) {
	f.cacheMu.RLock()
	statfs := f.statfsCache
	f.cacheMu.RUnlock()
	if statfs.valid && time.Now().Before(statfs.expires) {
		return statfs.out, true
	}
	return fuse.StatfsOut{}, false
}

func (f *sftpFS) setCachedStatfs(out fuse.StatfsOut) {
	f.cacheMu.Lock()
	f.statfsCache = cachedStatfs{
		out:     out,
		valid:   true,
		expires: time.Now().Add(statfsCacheTTL),
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) onEntryCreated(parent, child string, info os.FileInfo) {
	f.cacheMu.Lock()
	delete(f.dirCache, parent)
	delete(f.readlinkCache, child)
	if info != nil {
		f.attrCache[child] = cachedAttr{
			fileInfo: info,
			expires:  time.Now().Add(cacheTTL),
		}
	} else {
		delete(f.attrCache, child)
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) onEntryRemoved(parent, child string, isDir bool) {
	f.cacheMu.Lock()
	delete(f.dirCache, parent)
	delete(f.attrCache, child)
	delete(f.readlinkCache, child)
	if isDir {
		delete(f.dirCache, child)
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) onRenamed(oldParent, newParent, oldPath, newPath string) {
	oldPrefix := oldPath + "/"
	newPrefix := newPath + "/"
	f.cacheMu.Lock()
	delete(f.dirCache, oldParent)
	delete(f.dirCache, newParent)
	delete(f.dirCache, oldPath)
	delete(f.dirCache, newPath)
	delete(f.attrCache, oldPath)
	delete(f.attrCache, newPath)
	delete(f.readlinkCache, oldPath)
	delete(f.readlinkCache, newPath)
	for key := range f.dirCache {
		if strings.HasPrefix(key, oldPrefix) || strings.HasPrefix(key, newPrefix) {
			delete(f.dirCache, key)
		}
	}
	for key := range f.attrCache {
		if strings.HasPrefix(key, oldPrefix) || strings.HasPrefix(key, newPrefix) {
			delete(f.attrCache, key)
		}
	}
	for key := range f.readlinkCache {
		if strings.HasPrefix(key, oldPrefix) || strings.HasPrefix(key, newPrefix) {
			delete(f.readlinkCache, key)
		}
	}
	f.cacheMu.Unlock()
}

func (f *sftpFS) invalidateFile(p string) {
	f.cacheMu.Lock()
	delete(f.attrCache, p)
	delete(f.dirCache, path.Dir(p))
	f.cacheMu.Unlock()
}

func (n *sftpNode) remotePath() string {
	rel := n.Path(n.fsData.root.EmbeddedInode())
	if rel == "" {
		return "/"
	}
	return "/" + rel
}

func (n *sftpNode) childPath(name string) string {
	return path.Join(n.remotePath(), name)
}

func (n *sftpNode) Getattr(ctx context.Context, f fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	if f != nil {
		if fileGetattrer, ok := f.(fs.FileGetattrer); ok {
			return fileGetattrer.Getattr(ctx, out)
		}
	}

	remotePath := n.remotePath()
	if cacheAttr, ok := n.fsData.getCachedAttr(remotePath); ok {
		if cacheAttr.missing {
			return syscall.ENOENT
		}
		n.fsData.fillAttr(cacheAttr.fileInfo, &out.Attr)
		return fs.OK
	}

	fileInfo, err := n.fsData.client.Lstat(remotePath)
	if err != nil {
		errno := toErrno(err)
		if errno == syscall.ENOENT {
			n.fsData.setCachedMissing(remotePath)
		}
		return errno
	}
	n.fsData.setCachedAttr(remotePath, fileInfo)
	n.fsData.fillAttr(fileInfo, &out.Attr)
	return fs.OK
}

func (n *sftpNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	parent := n.remotePath()
	childPath := n.childPath(name)
	if cacheAttr, hasAttr, missingFromDir := n.fsData.lookupCache(parent, childPath, name); hasAttr {
		if cacheAttr.missing {
			return nil, syscall.ENOENT
		}
		n.fsData.fillAttr(cacheAttr.fileInfo, &out.Attr)
		child := n.NewInode(ctx, &sftpNode{fsData: n.fsData}, fs.StableAttr{Mode: out.Mode})
		return child, fs.OK
	} else if missingFromDir {
		return nil, syscall.ENOENT
	}

	fileInfo, err := n.fsData.client.Lstat(childPath)
	if err != nil {
		errno := toErrno(err)
		if errno == syscall.ENOENT {
			n.fsData.setCachedMissing(childPath)
		}
		return nil, errno
	}
	n.fsData.setCachedAttr(childPath, fileInfo)
	n.fsData.fillAttr(fileInfo, &out.Attr)
	child := n.NewInode(ctx, &sftpNode{fsData: n.fsData}, fs.StableAttr{Mode: out.Mode})
	return child, fs.OK
}

func (n *sftpNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	dir := n.remotePath()
	if dirCache, ok := n.fsData.getCachedDir(dir); ok {
		return fs.NewListDirStream(dirCache.entries), fs.OK
	}

	infos, err := n.fsData.client.ReadDirContext(ctx, dir)
	if err != nil {
		return nil, toErrno(err)
	}
	slices.SortFunc(infos, func(a, b os.FileInfo) int {
		return cmp.Compare(a.Name(), b.Name())
	})
	entries := n.fsData.setCachedDir(dir, infos)
	return fs.NewListDirStream(entries), fs.OK
}

func (n *sftpNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, 0, syscall.EINTR
	}
	p := n.remotePath()
	file, err := n.fsData.client.OpenFile(p, fuseFlagsToOS(flags))
	if err != nil {
		return nil, 0, toErrno(err)
	}
	var fuseFlags uint32
	if flags&syscall.O_ACCMODE == syscall.O_RDONLY {
		fuseFlags = fuse.FOPEN_KEEP_CACHE
	}
	return &sftpFileHandle{
		client: n.fsData.client,
		fsData: n.fsData,
		path:   p,
		file:   file,
	}, fuseFlags, fs.OK
}

func (n *sftpNode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, nil, 0, syscall.EINTR
	}
	childPath := n.childPath(name)
	openFlags := fuseFlagsToOS(flags) | os.O_CREATE
	file, err := n.fsData.client.OpenFile(childPath, openFlags)
	if err != nil {
		if openFlags&os.O_EXCL != 0 {
			if _, statErr := n.fsData.client.Lstat(childPath); statErr == nil {
				return nil, nil, 0, syscall.EEXIST
			}
		}
		return nil, nil, 0, toErrno(err)
	}

	_ = n.fsData.client.Chmod(childPath, posixModeToFileMode(mode))

	fileInfo, err := file.Stat()
	if err != nil {
		fileInfo, err = n.fsData.client.Lstat(childPath)
		if err != nil {
			_ = file.Close()
			n.fsData.invalidateFile(childPath)
			return nil, nil, 0, toErrno(err)
		}
	}

	n.fsData.onEntryCreated(n.remotePath(), childPath, fileInfo)
	n.fsData.fillAttr(fileInfo, &out.Attr)
	child := n.NewInode(ctx, &sftpNode{fsData: n.fsData}, fs.StableAttr{Mode: out.Mode})
	handle := &sftpFileHandle{
		client: n.fsData.client,
		fsData: n.fsData,
		path:   childPath,
		file:   file,
	}
	return child, handle, 0, fs.OK
}

func (n *sftpNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	childPath := n.childPath(name)
	if err := n.fsData.client.Mkdir(childPath); err != nil {
		if _, statErr := n.fsData.client.Lstat(childPath); statErr == nil {
			return nil, syscall.EEXIST
		}
		return nil, toErrno(err)
	}
	_ = n.fsData.client.Chmod(childPath, posixModeToFileMode(mode))

	fileInfo, err := n.fsData.client.Lstat(childPath)
	if err != nil {
		n.fsData.invalidateFile(childPath)
		return nil, toErrno(err)
	}
	n.fsData.onEntryCreated(n.remotePath(), childPath, fileInfo)
	n.fsData.fillAttr(fileInfo, &out.Attr)
	child := n.NewInode(ctx, &sftpNode{fsData: n.fsData}, fs.StableAttr{Mode: out.Mode})
	return child, fs.OK
}

func (n *sftpNode) Unlink(ctx context.Context, name string) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	childPath := n.childPath(name)
	if err := n.fsData.client.Remove(childPath); err != nil {
		return toErrno(err)
	}
	n.fsData.onEntryRemoved(n.remotePath(), childPath, false)
	return fs.OK
}

func (n *sftpNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	childPath := n.childPath(name)
	if err := n.fsData.client.RemoveDirectory(childPath); err != nil {
		if entries, readErr := n.fsData.client.ReadDir(childPath); readErr == nil && len(entries) > 0 {
			return syscall.ENOTEMPTY
		}
		return toErrno(err)
	}
	n.fsData.onEntryRemoved(n.remotePath(), childPath, true)
	return fs.OK
}

func (n *sftpNode) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	other, ok := newParent.(*sftpNode)
	if !ok || other.fsData != n.fsData {
		return syscall.EXDEV
	}
	if flags&renameExchange != 0 {
		return syscall.ENOTSUP
	}

	oldPath := n.childPath(name)
	newPath := other.childPath(newName)

	var err error
	if flags&renameNoReplace != 0 {
		if _, statErr := n.fsData.client.Lstat(newPath); statErr == nil {
			return syscall.EEXIST
		}
		err = n.fsData.client.Rename(oldPath, newPath)
	} else if _, hasPosixRename := n.fsData.client.HasExtension("posix-rename@openssh.com"); hasPosixRename {
		err = n.fsData.client.PosixRename(oldPath, newPath)
	} else {
		err = n.fsData.client.Rename(oldPath, newPath)
	}
	if err != nil {
		return toErrno(err)
	}
	n.fsData.onRenamed(n.remotePath(), other.remotePath(), oldPath, newPath)
	return fs.OK
}

func (n *sftpNode) Setattr(ctx context.Context, f fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	if fileSetattrer, ok := f.(fs.FileSetattrer); ok && fileSetattrer != nil {
		return fileSetattrer.Setattr(ctx, in, out)
	}
	return n.fsData.setattrPath(n.remotePath(), nil, in, out)
}

func (n *sftpNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	remotePath := n.remotePath()
	if target, ok := n.fsData.getCachedReadlink(remotePath); ok {
		return []byte(target), fs.OK
	}
	target, err := n.fsData.client.ReadLink(remotePath)
	if err != nil {
		return nil, toErrno(err)
	}
	n.fsData.setCachedReadlink(remotePath, target)
	return []byte(target), fs.OK
}

func (n *sftpNode) Symlink(ctx context.Context, target, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	childPath := n.childPath(name)
	if err := n.fsData.client.Symlink(target, childPath); err != nil {
		if _, statErr := n.fsData.client.Lstat(childPath); statErr == nil {
			return nil, syscall.EEXIST
		}
		return nil, toErrno(err)
	}
	fileInfo, err := n.fsData.client.Lstat(childPath)
	if err != nil {
		n.fsData.invalidateFile(childPath)
		return nil, toErrno(err)
	}
	n.fsData.onEntryCreated(n.remotePath(), childPath, fileInfo)
	n.fsData.fillAttr(fileInfo, &out.Attr)
	child := n.NewInode(ctx, &sftpNode{fsData: n.fsData}, fs.StableAttr{Mode: out.Mode})
	return child, fs.OK
}

func (n *sftpNode) Statfs(ctx context.Context, out *fuse.StatfsOut) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	if cached, ok := n.fsData.getCachedStatfs(); ok {
		*out = cached
		return fs.OK
	}
	if _, hasStatVfs := n.fsData.client.HasExtension("statvfs@openssh.com"); !hasStatVfs {
		n.fsData.setCachedStatfs(fuse.StatfsOut{})
		return fs.OK
	}
	statVFS, err := n.fsData.client.StatVFS(n.remotePath())
	if err != nil {
		return fs.OK
	}
	out.Blocks = statVFS.Blocks
	out.Bfree = statVFS.Bfree
	out.Bavail = statVFS.Bavail
	out.Files = statVFS.Files
	out.Ffree = statVFS.Ffree
	out.Bsize = uint32(statVFS.Bsize)
	out.Frsize = uint32(statVFS.Frsize)
	out.NameLen = uint32(statVFS.Namemax)
	n.fsData.setCachedStatfs(*out)
	return fs.OK
}

func (h *sftpFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if ctx.Err() != nil {
		return nil, syscall.EINTR
	}
	n, err := h.file.ReadAt(dest, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, toErrno(err)
	}
	return fuse.ReadResultData(dest[:n]), fs.OK
}

func (h *sftpFileHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	if ctx.Err() != nil {
		return 0, syscall.EINTR
	}
	n, err := h.file.WriteAt(data, off)
	if n > 0 || err == nil {
		h.dirty.Store(true)
		h.fsData.invalidateFile(h.path)
	}
	if err != nil {
		return uint32(n), toErrno(err)
	}
	return uint32(n), fs.OK
}

func (h *sftpFileHandle) Flush(ctx context.Context) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	return fs.OK
}

func (h *sftpFileHandle) Fsync(ctx context.Context, _ uint32) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	return fs.OK
}

func (h *sftpFileHandle) Getattr(ctx context.Context, out *fuse.AttrOut) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	if !h.dirty.Load() {
		if attrCache, ok := h.fsData.getCachedAttr(h.path); ok && !attrCache.missing {
			h.fsData.fillAttr(attrCache.fileInfo, &out.Attr)
			return fs.OK
		}
	}
	fileInfo, err := h.file.Stat()
	if err != nil {
		fileInfo, err = h.client.Lstat(h.path)
		if err != nil {
			return toErrno(err)
		}
	}
	h.fsData.setCachedAttr(h.path, fileInfo)
	h.fsData.fillAttr(fileInfo, &out.Attr)
	return fs.OK
}

func (h *sftpFileHandle) Setattr(ctx context.Context, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if ctx.Err() != nil {
		return syscall.EINTR
	}
	return h.fsData.setattrPath(h.path, h.file, in, out)
}

func (h *sftpFileHandle) Release(_ context.Context) syscall.Errno {
	h.closeOnce.Do(func() {
		if h.file != nil {
			h.closeErr = h.file.Close()
		}
		if h.dirty.Load() {
			h.fsData.invalidateFile(h.path)
		}
	})
	return toErrno(h.closeErr)
}

func (f *sftpFS) setattrPath(attrPath string, openFile *sftp.File, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if mode, ok := in.GetMode(); ok {
		if err := f.client.Chmod(attrPath, posixModeToFileMode(mode)); err != nil {
			return toErrno(err)
		}
	}

	uid, uok := in.GetUID()
	gid, gok := in.GetGID()
	if uok || gok {
		newUID := -1
		newGID := -1
		if uok {
			newUID = int(uid)
		}
		if gok {
			newGID = int(gid)
		}
		if err := f.client.Chown(attrPath, newUID, newGID); err != nil {
			return toErrno(err)
		}
	}

	if size, ok := in.GetSize(); ok {
		var err error
		if openFile != nil {
			err = openFile.Truncate(int64(size))
		} else {
			err = f.client.Truncate(attrPath, int64(size))
		}
		if err != nil {
			return toErrno(err)
		}
	}

	mtime, mok := in.GetMTime()
	atime, aok := in.GetATime()
	if mok || aok {
		if !mok || !aok {
			fileInfo, err := f.client.Lstat(attrPath)
			if err != nil {
				return toErrno(err)
			}
			currentAtime, currentMtime := extractTimes(fileInfo)
			if !aok {
				atime = currentAtime
			}
			if !mok {
				mtime = currentMtime
			}
		}
		if err := f.client.Chtimes(attrPath, atime, mtime); err != nil {
			return toErrno(err)
		}
	}

	fileInfo, err := f.client.Lstat(attrPath)
	if err != nil {
		f.invalidateFile(attrPath)
		return toErrno(err)
	}
	f.onEntryCreated(path.Dir(attrPath), attrPath, fileInfo)
	f.fillAttr(fileInfo, &out.Attr)
	return fs.OK
}

func (f *sftpFS) fillAttr(fileInfo os.FileInfo, out *fuse.Attr) {
	size := uint64(max(0, fileInfo.Size()))
	out.Size = size
	out.Blocks = (size + 511) / 512
	out.Blksize = 4096
	out.Mode = fileModeToPOSIX(fileInfo.Mode())
	if fileInfo.IsDir() {
		out.Nlink = 2
	} else {
		out.Nlink = 1
	}

	mtime := fileInfo.ModTime()
	out.Mtime = uint64(max(0, mtime.Unix()))
	out.Mtimensec = uint32(mtime.Nanosecond())
	out.Atime = out.Mtime
	out.Atimensec = out.Mtimensec
	out.Ctime = out.Mtime
	out.Ctimensec = out.Mtimensec

	if fileStat, ok := fileInfo.Sys().(*sftp.FileStat); ok && fileStat != nil {
		out.Uid = fileStat.UID
		out.Gid = fileStat.GID
		if fileStat.Atime != 0 {
			out.Atime = uint64(fileStat.Atime)
			out.Atimensec = 0
		}
		if fileStat.Mtime != 0 {
			out.Mtime = uint64(fileStat.Mtime)
			out.Mtimensec = 0
		}
	} else {
		out.Uid = f.defaultUID
		out.Gid = f.defaultGID
	}
}

func extractTimes(fi os.FileInfo) (atime, mtime time.Time) {
	mtime = fi.ModTime()
	atime = mtime
	if fileStat, ok := fi.Sys().(*sftp.FileStat); ok && fileStat != nil {
		if fileStat.Atime != 0 {
			atime = fileStat.AccessTime()
		}
		if fileStat.Mtime != 0 {
			mtime = fileStat.ModTime()
		}
	}
	return atime, mtime
}

func fuseFlagsToOS(flags uint32) int {
	openFlags := int(flags & syscall.O_ACCMODE)
	if flags&syscall.O_TRUNC != 0 {
		openFlags |= os.O_TRUNC
	}
	if flags&syscall.O_EXCL != 0 {
		openFlags |= os.O_EXCL
	}
	if flags&syscall.O_CREAT != 0 {
		openFlags |= os.O_CREATE
	}
	return openFlags
}

func posixModeToFileMode(m uint32) os.FileMode {
	mode := os.FileMode(m & 0o777)
	if m&syscall.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if m&syscall.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if m&syscall.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	return mode
}

func fileModeToPOSIX(m os.FileMode) uint32 {
	perm := uint32(m & os.ModePerm)
	if m&os.ModeSetuid != 0 {
		perm |= syscall.S_ISUID
	}
	if m&os.ModeSetgid != 0 {
		perm |= syscall.S_ISGID
	}
	if m&os.ModeSticky != 0 {
		perm |= syscall.S_ISVTX
	}
	switch {
	case m.IsDir():
		perm |= syscall.S_IFDIR
	case m&os.ModeSymlink != 0:
		perm |= syscall.S_IFLNK
	case m&os.ModeNamedPipe != 0:
		perm |= syscall.S_IFIFO
	case m&os.ModeSocket != 0:
		perm |= syscall.S_IFSOCK
	case m&os.ModeDevice != 0:
		if m&os.ModeCharDevice != 0 {
			perm |= syscall.S_IFCHR
		} else {
			perm |= syscall.S_IFBLK
		}
	default:
		perm |= syscall.S_IFREG
	}
	return perm
}

func toErrno(err error) syscall.Errno {
	if err == nil {
		return fs.OK
	}
	if errno, isErrno := errors.AsType[syscall.Errno](err); isErrno {
		return errno
	}
	if errors.Is(err, os.ErrNotExist) {
		return syscall.ENOENT
	}
	if errors.Is(err, os.ErrPermission) {
		return syscall.EACCES
	}
	if errors.Is(err, os.ErrExist) {
		return syscall.EEXIST
	}
	if errors.Is(err, context.Canceled) {
		return syscall.EINTR
	}
	if statusErr, isStatusError := errors.AsType[*sftp.StatusError](err); isStatusError {
		switch statusErr.FxCode() {
		case sftp.ErrSSHFxOk:
			return fs.OK
		case sftp.ErrSSHFxNoSuchFile:
			return syscall.ENOENT
		case sftp.ErrSSHFxPermissionDenied:
			return syscall.EACCES
		case sftp.ErrSSHFxOpUnsupported:
			return syscall.ENOTSUP
		case sftp.ErrSSHFxBadMessage:
			return syscall.EPROTO
		case sftp.ErrSSHFxNoConnection, sftp.ErrSSHFxConnectionLost:
			return syscall.ENOTCONN
		default:
			return syscall.EIO
		}
	}
	return syscall.EIO
}
