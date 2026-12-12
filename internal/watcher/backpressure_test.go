package watcher

// B02:背压、超长行与轮转续读语义固化。
// 约定:慢消费者不丢行(发送受 ctx 控制、队列缓冲);超长行有可观察截断标记;
// 重启不做偏移续读,重复由上层事件去重归并(B01)。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestB02LongLineTruncatedWithMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	long := strings.Repeat("x", 200)
	if err := os.WriteFile(path, []byte("before\n"+long+"\nafter\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := NewWithOptions(path, 30*time.Millisecond, 64).Tail(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	deadline := time.Now().Add(2 * time.Second)
	for len(lines) < 3 && time.Now().Before(deadline) {
		select {
		case ln := <-ch:
			lines = append(lines, ln)
		case <-ctx.Done():
			t.Fatal("timeout waiting for lines")
		}
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "before") || !strings.Contains(joined, "after") {
		t.Fatalf("normal lines lost: %v", lines)
	}
	if !strings.Contains(joined, "[line truncated") {
		t.Fatalf("long line must carry truncation marker: %v", lines)
	}
}

func TestB02SlowConsumerReceivesAllLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	var b strings.Builder
	for i := 0; i < 50; i++ {
		b.WriteString("line-")
		b.WriteString(string(rune('a' + i%26)))
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := New(path, 20*time.Millisecond).Tail(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	// 故意让消费者慢于生产者(每行 sleep 1ms),队列缓冲应吸收抖动而不丢行
	seen := 0
	for seen < 50 {
		select {
		case <-ch:
			seen++
			time.Sleep(time.Millisecond)
		case <-ctx.Done():
			t.Fatalf("slow consumer saw %d/50 lines", seen)
		}
	}
	if seen != 50 {
		t.Fatalf("seen=%d want 50", seen)
	}
}

func TestB02RotationFollowsNewFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := New(path, 20*time.Millisecond).Tail(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	// 读到 old 后轮转:rename 原文件,新建同名文件写 new
	select {
	case ln := <-ch:
		if ln != "old" {
			t.Fatalf("first line=%q", ln)
		}
	case <-ctx.Done():
		t.Fatal("timeout reading old line")
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		select {
		case ln := <-ch:
			if ln == "new" {
				return // tail -F 跟随新文件成功
			}
		case <-ctx.Done():
			t.Fatal("rotation not followed")
		}
		if time.Now().After(deadline) {
			t.Fatal("rotation timeout")
		}
	}
}
