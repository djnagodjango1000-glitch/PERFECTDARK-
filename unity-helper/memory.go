// Package main provides a volatile, bounded volume for a separate PD session.
// Only files directly under /unity are writable. No paths map to host storage.
package main

import (
	"path"
	"strings"
	"sync"

	"github.com/winfsp/cgofuse/fuse"
)

const (
	page     = 64 << 10
	GiB      = 1 << 30
	maxFiles = 131072
	noHandle = ^uint64(0)
)

type file struct {
	name  string
	stat  fuse.Stat_t
	pages map[int64][]byte
	refs  int
}

func (f *file) dir() bool { return f.stat.Mode&fuse.S_IFDIR != 0 }

type volume struct {
	fuse.FileSystemBase
	mu                               sync.Mutex
	capacity, used, written, refused int64
	nodes                            map[string]*file
	handles                          map[uint64]*file
	serial                           uint64
	live                             int
}

func newVolume(size int64) *volume {
	v := &volume{capacity: size / page * page, nodes: make(map[string]*file), handles: make(map[uint64]*file)}
	v.add("/", true)
	v.add("/unity", true)
	return v
}

// File names are case insensitive in this volume, but keep original spelling.
func key(name string) string { return strings.ToLower(name) }
func valid(name string) bool {
	base := path.Base(name)
	return path.Clean(name) == name && key(path.Dir(name)) == "/unity" &&
		base != "." && base != ".." && !strings.ContainsAny(base, "\\:\x00") && len([]rune(base)) <= 255
}

func (v *volume) add(name string, dir bool) *file {
	v.serial++
	mode := uint32(fuse.S_IFREG | 0600)
	if dir {
		mode = fuse.S_IFDIR | 0700
	}
	now := fuse.Now()
	f := &file{name: name, stat: fuse.Stat_t{Ino: v.serial, Mode: mode, Nlink: 1, Atim: now, Mtim: now, Ctim: now, Birthtim: now, Blksize: page}, pages: make(map[int64][]byte)}
	v.nodes[key(name)] = f
	v.live++
	return f
}

func (v *volume) lookup(name string, h uint64) *file {
	if h == noHandle || h == 0 {
		return v.nodes[key(name)]
	}
	return v.handles[h]
}
func (v *volume) hold(f *file) (int, uint64) {
	v.serial++
	v.handles[v.serial] = f
	f.refs++
	return 0, v.serial
}
func (v *volume) create(name string) (int, *file) {
	if !valid(name) {
		return -fuse.EACCES, nil
	}
	if v.nodes[key(name)] != nil {
		return -fuse.EEXIST, nil
	}
	if v.live >= maxFiles {
		return -fuse.ENOSPC, nil
	}
	return 0, v.add(name, false)
}
func (v *volume) Create(name string, flags int, mode uint32) (int, uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	err, f := v.create(name)
	if err != 0 {
		return err, noHandle
	}
	return v.hold(f)
}
func (v *volume) Mknod(name string, mode uint32, dev uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if mode&fuse.S_IFMT != fuse.S_IFREG {
		return -fuse.EACCES
	}
	err, _ := v.create(name)
	return err
}
func (v *volume) Mkdir(name string, mode uint32) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.nodes[key(name)] != nil {
		return -fuse.EEXIST
	}
	return -fuse.EACCES
}
func (v *volume) Open(name string, flags int) (int, uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(name)]
	if f == nil {
		return -fuse.ENOENT, noHandle
	}
	if f.dir() {
		return -fuse.EISDIR, noHandle
	}
	if flags&fuse.O_TRUNC != 0 {
		v.resize(f, 0)
	}
	return v.hold(f)
}
func (v *volume) Opendir(name string) (int, uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(name)]
	if f == nil {
		return -fuse.ENOENT, noHandle
	}
	if !f.dir() {
		return -fuse.ENOTDIR, noHandle
	}
	return v.hold(f)
}
func (v *volume) discard(f *file) {
	// Windows can keep a file handle open across unlink or replacement.
	if f.stat.Nlink == 0 && f.refs == 0 {
		v.used -= int64(len(f.pages)) * page
		f.pages = nil
		v.live--
	}
}
func (v *volume) Release(_ string, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.handles[h]
	if f == nil {
		return -fuse.EBADF
	}
	delete(v.handles, h)
	f.refs--
	v.discard(f)
	return 0
}
func (v *volume) Releasedir(name string, h uint64) int { return v.Release(name, h) }
func (v *volume) detach(f *file) {
	delete(v.nodes, key(f.name))
	f.stat.Nlink = 0
	v.discard(f)
}
func (v *volume) Unlink(name string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(name)]
	if f == nil {
		return -fuse.ENOENT
	}
	if f.dir() {
		return -fuse.EISDIR
	}
	v.detach(f)
	return 0
}
func (v *volume) Rename(old, newName string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(old)]
	if f == nil {
		return -fuse.ENOENT
	}
	if f.dir() || !valid(newName) {
		return -fuse.EACCES
	}
	if dst := v.nodes[key(newName)]; dst != nil && dst != f {
		v.detach(dst)
	}
	delete(v.nodes, key(old))
	f.name = newName
	f.stat.Ctim = fuse.Now()
	v.nodes[key(newName)] = f
	return 0
}
func (v *volume) Statfs(_ string, s *fuse.Statfs_t) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	free := uint64(v.capacity-v.used) / 4096
	*s = fuse.Statfs_t{Bsize: 4096, Frsize: 4096, Blocks: uint64(v.capacity) / 4096, Bfree: free, Bavail: free,
		Files: maxFiles, Ffree: uint64(maxFiles - v.live), Favail: uint64(maxFiles - v.live), Namemax: 255}
	return 0
}
func (v *volume) Getattr(name string, s *fuse.Stat_t, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT
	}
	*s = f.stat
	return 0
}
func (v *volume) Getpath(name string, h uint64) (int, string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT, ""
	}
	return 0, f.name
}
func (v *volume) Readdir(name string, fill func(string, *fuse.Stat_t, int64) bool, _ int64, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT
	}
	if !f.dir() {
		return -fuse.ENOTDIR
	}
	if !fill(".", &f.stat, 0) || !fill("..", &v.nodes["/"].stat, 0) {
		return 0
	}
	if f.name == "/" {
		fill("unity", &v.nodes["/unity"].stat, 0)
		return 0
	}
	for _, child := range v.nodes {
		if !child.dir() && !fill(path.Base(child.name), &child.stat, 0) {
			break
		}
	}
	return 0
}
func (v *volume) Utimens(name string, t []fuse.Timespec) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(name)]
	if f == nil {
		return -fuse.ENOENT
	}
	now := fuse.Now()
	f.stat.Ctim = now
	if len(t) == 2 {
		f.stat.Atim = t[0]
		f.stat.Mtim = t[1]
	} else {
		f.stat.Atim = now
		f.stat.Mtim = now
	}
	return 0
}
func (v *volume) resize(f *file, size int64) {
	if size < f.stat.Size {
		for i := range f.pages {
			if i*page >= size {
				delete(f.pages, i)
				v.used -= page
			}
		}
		if tail := size % page; tail != 0 && f.pages[size/page] != nil {
			clear(f.pages[size/page][tail:])
		}
	}
	f.stat.Size = size
	f.stat.Blocks = int64(len(f.pages)) * page / 512
	f.stat.Mtim = fuse.Now()
	f.stat.Ctim = f.stat.Mtim
}
func (v *volume) Truncate(name string, size int64, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT
	}
	if f.dir() {
		return -fuse.EISDIR
	}
	if size < 0 {
		return -fuse.EINVAL
	}
	if size > v.capacity {
		return -fuse.EFBIG
	}
	v.resize(f, size)
	return 0
}
func (v *volume) Read(name string, buf []byte, off int64, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT
	}
	if f.dir() {
		return -fuse.EISDIR
	}
	if off < 0 {
		return -fuse.EINVAL
	}
	if off >= f.stat.Size {
		return 0
	}
	n := min(len(buf), int(f.stat.Size-off))
	for pos := 0; pos < n; {
		k := min(n-pos, int(page-off%page))
		if b := f.pages[off/page]; b != nil {
			copy(buf[pos:pos+k], b[off%page:])
		} else {
			clear(buf[pos : pos+k])
		}
		off += int64(k)
		pos += k
	}
	return n
}
func (v *volume) Write(name string, buf []byte, off int64, h uint64) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.lookup(name, h)
	if f == nil {
		return -fuse.ENOENT
	}
	if f.dir() {
		return -fuse.EISDIR
	}
	if off < 0 {
		return -fuse.EINVAL
	}
	if len(buf) == 0 {
		return 0
	}
	if off > v.capacity-int64(len(buf)) {
		v.refused++
		return -fuse.ENOSPC
	}
	end := off + int64(len(buf))
	// Reserve every required page before modifying any of the file's bytes.
	need := int64(0)
	for i := off / page; i <= (end-1)/page; i++ {
		if f.pages[i] == nil {
			need += page
		}
	}
	if need > v.capacity-v.used {
		v.refused++
		return -fuse.ENOSPC
	}
	for pos := 0; pos < len(buf); {
		i := off / page
		if f.pages[i] == nil {
			f.pages[i] = make([]byte, page)
			v.used += page
		}
		k := copy(f.pages[i][off%page:], buf[pos:])
		off += int64(k)
		pos += k
	}
	v.written += int64(len(buf))
	v.resize(f, max(end, f.stat.Size))
	return len(buf)
}
func (v *volume) Flush(string, uint64) int       { return 0 }
func (v *volume) Fsync(string, bool, uint64) int { return 0 }

// Windows may update file attributes and timestamps separately from the data.
func (v *volume) metadata(name string, edit func(*fuse.Stat_t)) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	f := v.nodes[key(name)]
	if f == nil {
		return -fuse.ENOENT
	}
	f.stat.Ctim = fuse.Now()
	edit(&f.stat)
	return 0
}

func (v *volume) Chflags(name string, flags uint32) int {
	return v.metadata(name, func(s *fuse.Stat_t) { s.Flags = flags })
}

func (v *volume) Setcrtime(name string, t fuse.Timespec) int {
	return v.metadata(name, func(s *fuse.Stat_t) { s.Birthtim = t })
}

func (v *volume) Setchgtime(name string, t fuse.Timespec) int {
	return v.metadata(name, func(s *fuse.Stat_t) { s.Ctim = t })
}
