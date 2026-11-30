package transport

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestReadBoundedLineCapsOversizedLineAndResumesNextLine(t *testing.T) {
	oversized := strings.Repeat("x", 2048) + "\nnext line\n"
	reader := bufio.NewReaderSize(strings.NewReader(oversized), 64)

	first, err := readBoundedLine(reader, 128)
	if err != nil {
		t.Fatalf("first readBoundedLine() error = %v", err)
	}
	if len(first) != 128 || first != strings.Repeat("x", 128) {
		t.Fatalf("first len = %d, want 128 capped prefix", len(first))
	}

	second, err := readBoundedLine(reader, 128)
	if err != nil {
		t.Fatalf("second readBoundedLine() error = %v", err)
	}
	if second != "next line\n" {
		t.Fatalf("second = %q, want %q", second, "next line\\n")
	}

	third, err := readBoundedLine(reader, 128)
	if err != io.EOF || third != "" {
		t.Fatalf("third = (%q, %v), want (\"\", io.EOF)", third, err)
	}
}

func TestReadJSONLineHandlesFastPathMultiChunkAndLimits(t *testing.T) {
	t.Run("fast path and trailing EOF without newline", func(t *testing.T) {
		reader := bufio.NewReaderSize(strings.NewReader("  {\"a\":1}\n{\"b\":2}"), 1024)
		line1, err := readJSONLine(reader, 1024)
		if err != nil || string(line1) != `{"a":1}` {
			t.Fatalf("line1 = (%q, %v), want {\"a\":1}", line1, err)
		}
		line2, err := readJSONLine(reader, 1024)
		if err != nil || string(line2) != `{"b":2}` {
			t.Fatalf("line2 = (%q, %v), want {\"b\":2}", line2, err)
		}
		if _, err := readJSONLine(reader, 1024); err != io.EOF {
			t.Fatalf("eof err = %v, want io.EOF", err)
		}
	})

	t.Run("multi-chunk line across small bufio buffer", func(t *testing.T) {
		payload := `{"data":"` + strings.Repeat("a", 500) + `"}`
		reader := bufio.NewReaderSize(strings.NewReader(payload+"\n"), 64)
		got, err := readJSONLine(reader, 2048)
		if err != nil {
			t.Fatalf("readJSONLine() error = %v", err)
		}
		if string(got) != payload {
			t.Fatalf("got len %d, want %d", len(got), len(payload))
		}
	})

	t.Run("exceeds maxBufferSize", func(t *testing.T) {
		payload := strings.Repeat("a", 200) + "\n"
		reader := bufio.NewReaderSize(strings.NewReader(payload), 64)
		if _, err := readJSONLine(reader, 128); err == nil {
			t.Fatal("expected buffer limit error, got nil")
		}
	})
}

func BenchmarkReadJSONLine(b *testing.B) {
	line := []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("hello ", 64) + `"}]}}` + "\n")
	raw := bytes.Repeat(line, 1024)
	src := bytes.NewReader(raw)
	reader := bufio.NewReaderSize(src, defaultReadBufferSize)

	b.ReportAllocs()
	for b.Loop() {
		got, err := readJSONLine(reader, defaultMaxBufferSize)
		if err == io.EOF {
			src.Reset(raw)
			reader.Reset(src)
			got, err = readJSONLine(reader, defaultMaxBufferSize)
		}
		if err != nil || len(got) == 0 {
			b.Fatalf("readJSONLine() = (%d, %v)", len(got), err)
		}
	}
}
