package main

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"testing"

	"github.com/winfsp/cgofuse/fuse"
)

func create(t *testing.T, v *volume, p string) uint64 {
	t.Helper()
	status, h := v.Create(p, 0, 0600)
	if status != 0 {
		t.Fatal("create", p, status)
	}
	return h
}

func TestScope(t *testing.T) {
	v := newVolume(page)
	for _, bad := range []string{"/other", "/unity/../outside", "/unity/sub/a", "/unity/a:stream", "/unity/a\\b", "/unity/."} {
		if code, _ := v.Create(bad, 0, 0); code == 0 {
			t.Fatal(bad)
		}
	}
	h := create(t, v, "/unity/試験A+")
	if code, _ := v.Create("/UNITY/試験a+", 0, 0); code != -fuse.EEXIST {
		t.Fatal(code)
	}
	if code, name := v.Getpath("/unity/試験a+", noHandle); code != 0 || name != "/unity/試験A+" {
		t.Fatal(code, name)
	}
	if v.Rename("/unity/試験A+", "/outside") == 0 {
		t.Fatal("escaped")
	}
	if v.Release("", h) != 0 || v.Release("", h) != -fuse.EBADF {
		t.Fatal("release")
	}
	if v.Unlink("/unity") == 0 {
		t.Fatal("removed root")
	}
}

func TestSparseReadAndTruncate(t *testing.T) {
	v := newVolume(8 * GiB)
	h := create(t, v, "/unity/cache")
	offset := int64(5*GiB - 2)
	if v.Write("", []byte("abcd"), offset, h) != 4 || v.used != page*2 {
		t.Fatal("sparse allocation")
	}
	b := bytes.Repeat([]byte{255}, 8)
	if n := v.Read("", b, offset-2, h); n != 6 || !bytes.Equal(b[:6], []byte{0, 0, 'a', 'b', 'c', 'd'}) {
		t.Fatal(n, b)
	}
	if v.Truncate("", offset+1, h) != 0 || v.used != page {
		t.Fatal("truncate")
	}
	if v.Truncate("", offset+4, h) != 0 || v.Read("", b, offset, h) != 4 || !bytes.Equal(b[:4], []byte{'a', 0, 0, 0}) {
		t.Fatal(b)
	}
	if v.Read("", b, offset+4, h) != 0 {
		t.Fatal("EOF")
	}
}

func TestFullWriteAtomic(t *testing.T) {
	v := newVolume(2 * page)
	a := create(t, v, "/unity/a")
	b := create(t, v, "/unity/b")
	v.Write("", []byte("x"), page-1, a)
	v.Write("", []byte("b"), 0, b)
	if v.Write("", []byte("yz"), page-1, a) != -fuse.ENOSPC {
		t.Fatal("should have failed")
	}
	if v.Write("", []byte("bad"), math.MaxInt64, a) != -fuse.ENOSPC {
		t.Fatal("overflow")
	}
	var s fuse.Statfs_t
	v.Statfs("/", &s)
	if s.Bavail != 0 || s.Blocks*s.Frsize != page*2 {
		t.Fatal(s)
	}
	buf := make([]byte, 2)
	if v.Read("", buf, page-1, a) != 1 || buf[0] != 'x' {
		t.Fatal("partial write")
	}
	if v.Write("", []byte("z"), page-1, a) != 1 {
		t.Fatal("existing block overwrite")
	}
	if v.Unlink("/unity/b") != 0 || v.used != 2*page {
		t.Fatal("open handle lost")
	}
	if v.Release("", b) != 0 || v.used != page {
		t.Fatal("leaked quota")
	}
	if v.Write("", []byte("yz"), page-1, a) != 2 {
		t.Fatal("did not reclaim")
	}
}

func TestReplaceAndReopen(t *testing.T) {
	v := newVolume(2 * page)
	a := create(t, v, "/unity/ab+")
	b := create(t, v, "/unity/ab-")
	v.Write("", []byte("a"), 0, a)
	v.Write("", []byte("b"), 0, b)
	if v.Rename("/unity/ab+", "/unity/ab-") != 0 {
		t.Fatal("rename")
	}
	buf := make([]byte, 1)
	if v.Read("", buf, 0, b) != 1 || buf[0] != 'b' {
		t.Fatal("old handle")
	}
	if v.Read("/unity/ab-", buf, 0, noHandle) != 1 || buf[0] != 'a' {
		t.Fatal("new file")
	}
	v.Release("", b)
	v.Release("", a)
	if code, _ := v.Open("/unity/ab-", fuse.O_TRUNC); code != 0 || v.used != 0 {
		t.Fatal("O_TRUNC")
	}
	fresh := newVolume(2 * page)
	if code, _ := fresh.Open("/unity/ab-", 0); code != -fuse.ENOENT {
		t.Fatal("unexpected persistence")
	}
}

func TestRandomOffsets(t *testing.T) {
	v := newVolume(8 * page)
	h := create(t, v, "/unity/file")
	r := rand.New(rand.NewPCG(5, 11))
	const maxSize = page * 8
	var ref []byte
	buf := make([]byte, maxSize)
	for step := 0; step < 1500; step++ {
		pos := r.IntN(maxSize)
		if step%5 == 0 {
			if v.Truncate("", int64(pos), h) != 0 {
				t.Fatal(step)
			}
			if pos > len(ref) {
				ref = append(ref, make([]byte, pos-len(ref))...)
			} else {
				ref = ref[:pos]
			}
		} else {
			data := bytes.Repeat([]byte{byte(step)}, min(maxSize-pos, 1+r.IntN(32768)))
			if v.Write("", data, int64(pos), h) != len(data) {
				t.Fatal(step)
			}
			if pos+len(data) > len(ref) {
				ref = append(ref, make([]byte, pos+len(data)-len(ref))...)
			}
			copy(ref[pos:], data)
		}
		got := v.Read("", buf, 0, h)
		if got != len(ref) || !bytes.Equal(ref, buf[:got]) {
			t.Fatal(step, got, len(ref))
		}
	}
}

func TestConcurrentFiles(t *testing.T) {
	v := newVolume(16 * page)
	var wg sync.WaitGroup
	for i := range 16 {
		name := fmt.Sprintf("/unity/test%d", i)
		h := create(t, v, name)
		wg.Go(func() {
			b := bytes.Repeat([]byte{byte(i)}, 4096)
			for k := range 64 {
				if v.Write("", b, int64(k%16*4096), h) != len(b) {
					t.Error("write")
				}
			}
			if v.Release("", h) != 0 || v.Unlink(name) != 0 {
				t.Error("cleanup")
			}
		})
	}
	wg.Wait()
	if v.used != 0 || v.live != 2 || v.written != 4194304 {
		t.Fatal(v.used, v.live, v.written)
	}
}

func TestDirectoryAndMetadata(t *testing.T) {
	v := newVolume(page)
	h := create(t, v, "/unity/test")
	if v.Chflags("/unity/test", 32) != 0 || v.Setcrtime("/unity/test", fuse.Timespec{Sec: 100}) != 0 || v.Setchgtime("/unity/test", fuse.Timespec{Sec: 200}) != 0 {
		t.Fatal("attributes")
	}
	var s fuse.Stat_t
	if v.Getattr("", &s, h) != 0 || s.Flags != 32 || s.Birthtim.Sec != 100 || s.Ctim.Sec != 200 {
		t.Fatal(s)
	}
	code, dh := v.Opendir("/unity")
	if code != 0 {
		t.Fatal(code)
	}
	var names []string
	v.Readdir("", func(n string, _ *fuse.Stat_t, _ int64) bool { names = append(names, n); return true }, 0, dh)
	if len(names) != 3 || names[2] != "test" {
		t.Fatal(names)
	}
	if v.Releasedir("", dh) != 0 {
		t.Fatal("releasedir")
	}
}
