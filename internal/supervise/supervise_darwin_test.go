//go:build darwin && cgo

package supervise

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestControlSocketLongPathPreservesWorkingDirectory(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(t.TempDir(), strings.Repeat("long-directory-", 12))
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "control.socket")
	if len(path) <= 103 {
		t.Fatal("fixture is not long")
	}
	listener, err := ListenControlSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err := ListenControlSocket(path); err == nil {
		t.Fatal("overwrote an existing socket")
	}
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	group.Add(1)
	go func() {
		defer group.Done()
		for range 200 {
			current, err := os.Getwd()
			if err != nil || current != cwd {
				t.Errorf("process cwd changed: %s %v", current, err)
				return
			}
			if _, err := os.ReadFile("launch.go"); err != nil {
				t.Errorf("ambient relative read changed: %v", err)
				return
			}
		}
	}()
	defer group.Wait()
	conn, err := dialControlSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	peer.SetDeadline(time.Now().Add(5 * time.Second))
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4)
	if _, err := io.ReadFull(peer, data); err != nil || string(data) != "ping" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	listener.Close()
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("listener removed host-owned path: %v", err)
	}
	if current, err := os.Getwd(); err != nil || current != cwd {
		t.Fatalf("cwd=%s err=%v", current, err)
	}
}

func TestControlSocketRejectsInvalidPaths(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative", "/", filepath.Join(root, strings.Repeat("x", 104)), filepath.Join(alias, "s"), root + "/../s", root + "/s\x00"} {
		if listener, err := ListenControlSocket(path); err == nil {
			listener.Close()
			t.Errorf("accepted %q", path)
		}
	}
	if conn, err := dialControlSocket(filepath.Join(target, "absent")); err == nil {
		conn.Close()
		t.Fatal("connected to missing endpoint")
	}
}

func connectionPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "nxs-wire-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(root, "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	sender, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := listener.AcceptUnix()
	if err != nil {
		sender.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { sender.Close(); receiver.Close() })
	for _, conn := range []*net.UnixConn{sender, receiver} {
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	return sender, receiver
}
func pipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r, w
}

func TestLaunchWirePreservesPipes(t *testing.T) {
	sender, receiver := connectionPair(t)
	inputR, inputW := pipe(t)
	outputR, outputW := pipe(t)
	errorR, errorW := pipe(t)
	want := Launch{Version: 1, Command: "/bin/sh", Directory: "/tmp", Env: []string{"TOKEN=not-a-real-secret"}}
	if err := SendLaunch(sender, want, [3]*os.File{inputR, outputW, errorW}); err != nil {
		t.Fatal(err)
	}
	got, files, err := receiveLaunch(receiver)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	if got.Command != want.Command || got.Env[0] != want.Env[0] {
		t.Fatal("launch input changed")
	}
	if _, err := inputW.WriteString("in"); err != nil {
		t.Fatal(err)
	}
	inputW.Close()
	data, err := io.ReadAll(files[0])
	if err != nil || string(data) != "in" {
		t.Fatalf("input: %q %v", data, err)
	}
	for i, pair := range [][2]*os.File{{files[1], outputR}, {files[2], errorR}} {
		if _, err := pair[0].WriteString("x"); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err := io.ReadFull(pair[1], b[:]); err != nil || b[0] != 'x' {
			t.Fatalf("output %d: %v", i, err)
		}
	}
}

func TestLaunchWireRejectsAndClosesTransferredDescriptors(t *testing.T) {
	for _, mode := range []string{"extra_fd", "many_rights", "wrong_direction", "wrong_type", "bad_marker", "missing_body", "oversized", "invalid_json", "unknown_field", "truncated_body"} {
		t.Run(mode, func(t *testing.T) {
			sender, receiver := connectionPair(t)
			inputR, inputW := pipe(t)
			outputR, outputW := pipe(t)
			errorR, errorW := pipe(t)
			fds := []int{int(inputR.Fd()), int(outputW.Fd()), int(errorW.Fd())}
			marker := byte(1)
			switch mode {
			case "extra_fd":
				fds = append(fds, int(errorW.Fd()))
			case "many_rights":
				for len(fds) < 200 {
					fds = append(fds, int(errorW.Fd()))
				}
			case "wrong_direction":
				fds[0] = int(inputW.Fd())
			case "wrong_type":
				file, err := os.Open(os.DevNull)
				if err != nil {
					t.Fatal(err)
				}
				defer file.Close()
				fds[0] = int(file.Fd())
			case "bad_marker":
				marker = 2
			}
			if _, _, err := sender.WriteMsgUnix([]byte{marker}, unix.UnixRights(fds...), nil); err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(Launch{Version: 1, Command: "/bin/sh", Directory: "/tmp"})
			switch mode {
			case "invalid_json":
				data = []byte("{")
			case "unknown_field":
				data = []byte(`{"version":1,"command":"/bin/sh","directory":"/tmp","grant":true}`)
			}
			var size [4]byte
			binary.BigEndian.PutUint32(size[:], uint32(len(data)))
			if mode == "oversized" {
				binary.BigEndian.PutUint32(size[:], maxLaunchBytes+1)
			}
			if mode != "missing_body" {
				if _, err := sender.Write(size[:]); err != nil {
					t.Fatal(err)
				}
				if mode == "truncated_body" {
					data = data[:len(data)-1]
				}
				if _, err := sender.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			sender.Close()
			_, files, err := receiveLaunch(receiver)
			if err == nil {
				for _, f := range files {
					f.Close()
				}
				t.Fatal("invalid frame accepted")
			}
			for _, f := range files {
				if f != nil {
					t.Fatal("failure exposed received descriptor")
				}
			}
			// 接收端若漏掉任何 stdout 写端，此处不会得到 EOF。
			outputW.Close()
			errorW.Close()
			for _, reader := range []*os.File{outputR, errorR} {
				if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				data, err = io.ReadAll(reader)
				if err != nil || len(data) != 0 {
					t.Fatalf("descriptor retained: %v", err)
				}
			}
		})
	}
}

func TestDecodeRootExit(t *testing.T) {
	for _, test := range []struct {
		name         string
		data         int64
		code, signal int
		valid        bool
	}{
		{"success", 0, 0, 0, true}, {"failure", 7 << 8, 7, 0, true}, {"signal", int64(syscall.SIGKILL), 0, int(syscall.SIGKILL), true},
		{"negative", -1, 0, 0, false}, {"oversized", 1 << 16, 0, 0, false}, {"stopped", int64(syscall.SIGSTOP)<<8 | 0x7f, 0, 0, false}, {"continued", 0xffff, 0, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := decodeRootExit(202, test.data)
			if (err == nil) != test.valid {
				t.Fatalf("status=%#v %v", result, err)
			}
			if test.valid && (result.PID != 202 || result.Code != test.code || result.Signal != test.signal) {
				t.Fatalf("status=%#v", result)
			}
		})
	}
}
