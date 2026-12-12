package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/winfsp/cgofuse/fuse"
)

var kernel = syscall.NewLazyDLL("kernel32.dll")

func memoryAvailable() (int64, error) {
	var status struct {
		length, load                                                               uint32
		total, available, swap, swapAvailable, virtual, virtualAvailable, extended uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	ok, _, err := kernel.NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&status)))
	if ok == 0 {
		return 0, err
	}
	return int64(status.available), nil
}

func chooseDrive() (string, error) {
	mask, _, err := kernel.NewProc("GetLogicalDrives").Call()
	if mask == 0 {
		return "", err
	}
	for letter := 'R'; letter <= 'Z'; letter++ {
		if mask&(1<<(letter-'A')) == 0 {
			return string(letter) + ":", nil
		}
	}
	return "", fmt.Errorf("空きドライブ文字 R ～ Z がありません")
}

// Verify that Windows is looking at this instance before any file creation.
// The marker and its contents are generated in memory before mounting.
func probe(root, marker string) error {
	dir := filepath.Join(root+"\\", "unity")
	original := filepath.Join(dir, marker)
	renamed := original + "-test"
	for tries := 0; tries < 80; tries++ {
		b, err := os.ReadFile(original)
		if err == nil && string(b) == marker {
			break
		}
		if tries == 79 {
			return fmt.Errorf("仮想ドライブの識別に失敗しました")
		}
		time.Sleep(125 * time.Millisecond)
	}
	// Exercise create as well as resize, flush, rename, reopen and delete.
	if err := os.Remove(original); err != nil {
		return err
	}
	original += "-write"
	f, err := os.OpenFile(original, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	payload := []byte("cache-test")
	_, err = f.WriteAt(payload, page-2)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(original, renamed); err != nil {
		return err
	}
	b, err := os.ReadFile(renamed)
	if err != nil {
		return err
	}
	if len(b) != page-2+len(payload) || !bytes.Equal(b[page-2:], payload) {
		return fmt.Errorf("テストデータの不一致")
	}
	return os.Remove(renamed)
}

func mount(v *volume, drive string) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("マウント失敗。WinFsp の導入状況を確認してください。%v\n", r)
			ok = false
		}
	}()
	h := fuse.NewFileSystemHost(v)
	h.SetCapCaseInsensitive(true)
	h.SetCapReaddirPlus(true)
	return h.Mount(drive, []string{"-o", "uid=-1,gid=-1"})
}

func run(input *bufio.Scanner) error {
	// Let Windows search System32 and the WinFsp registered installation path.
	if ok, _, err := kernel.NewProc("SetDefaultDllDirectories").Call(0x800); ok == 0 {
		return err
	}
	drive, err := chooseDrive()
	if err != nil {
		return err
	}
	avail, err := memoryAvailable()
	if err != nil {
		return err
	}
	limit := avail / 2 / GiB
	fmt.Println("PD Unity RAM  |  Windows x64  |  試験版")
	fmt.Println("RAM 上の一時ドライブです。元の Unity は変更しません。Windows のページングは発生し得ます。")
	fmt.Println("終了・再起動・異常停止ですべて消えます。未完了の取得は再開できないおそれがあります。")
	fmt.Println("PD を終了した状態で使い、完成ファイルは必ず別の通常フォルダーに保存してください。")
	fmt.Printf("現在の空き物理メモリ %.1f GiB。データ用上限は最大 %d GiB。\n", float64(avail)/GiB, limit)
	if limit < 3 {
		return fmt.Errorf("空きメモリが不足しています。6 GiB 以上の空きが必要です")
	}
	fmt.Printf("上限を GiB 単位で入力（3 ～ %d、空欄で中止）> ", limit)
	if !input.Scan() || strings.TrimSpace(input.Text()) == "" {
		return nil
	}
	size, err := strconv.ParseInt(strings.TrimSpace(input.Text()), 10, 64)
	if err != nil || size < 3 || size > limit {
		return fmt.Errorf("指定範囲の整数を入力してください")
	}
	current, err := memoryAvailable()
	if err != nil {
		return err
	}
	if size*GiB > current/2 {
		return fmt.Errorf("空きメモリが減りました。上限を小さくしてください")
	}
	debug.SetMemoryLimit(size*GiB + 256<<20)
	v := newVolume(size * GiB)
	marker := "Test" + rand.Text()
	errc, fh := v.Create("/unity/"+marker, 0, 0600)
	if errc != 0 || v.Write("", []byte(marker), 0, fh) != len(marker) {
		return fmt.Errorf("初期化失敗")
	}
	v.Release("", fh)
	done := make(chan bool, 1)
	go func() { done <- mount(v, drive) }()
	ready := make(chan error, 1)
	go func() { ready <- probe(drive, marker) }()
	select {
	case <-done:
		return fmt.Errorf("ドライブを作成できません。WinFsp のインストールと空きドライブ文字を確認してください")
	case err = <-ready:
		if err != nil {
			return fmt.Errorf("起動テスト失敗。PD には使用しないでください。%w", err)
		}
	case <-time.After(25 * time.Second):
		return fmt.Errorf("起動確認がタイムアウトしました。PD には使用しないでください")
	}
	fmt.Printf("読み書きテスト成功。PD の「unityフォルダ（キャッシュ）」だけを %s\\unity に設定してください。\n", drive)
	fmt.Println("この画面を開いたまま使用してください。PD を正常終了してから Ctrl+C で破棄します。")
	fmt.Println("元に戻すときは、この画面を閉じる前に PD で元の Unity の保存先を指定してください。")
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	v.mu.Lock()
	baseline := v.written
	v.mu.Unlock()
	var lastUsed, lastRefused int64
	lastWritten := baseline
	for {
		select {
		case ok := <-done:
			if !ok {
				return fmt.Errorf("仮想ドライブの停止を検出しました")
			}
			return nil
		case <-tick.C:
			v.mu.Lock()
			used, written, refused := v.used, v.written, v.refused
			v.mu.Unlock()
			if used != lastUsed || written != lastWritten || refused != lastRefused {
				fmt.Printf("使用 %.1f / %d MiB  累積書き込み %.1f MiB  容量超過 %d 回\n", float64(used)/(1<<20), size*1024, float64(written-baseline)/(1<<20), refused)
				if used*10 >= v.capacity*9 || refused != lastRefused {
					fmt.Println("容量不足に注意。新しい取得を控え、PD の状態を確認してください。")
				}
				lastUsed, lastWritten, lastRefused = used, written, refused
			}
		}
	}
}

func main() {
	in := bufio.NewScanner(os.Stdin)
	if err := run(in); err != nil {
		fmt.Println(err)
		fmt.Print("Enter で閉じます。")
		in.Scan()
		os.Exit(1)
	}
}
