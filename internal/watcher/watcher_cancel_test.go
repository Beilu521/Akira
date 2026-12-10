package watcher

// A07 回归:输出队列满且下游停读时,ctx 取消必须让 Tail goroutine 立即停止生产并退出。
//
// 判据设计(确定性):
//   - 取消后不消费,等 500ms:修复实现中 goroutine 已退出并 close(out);
//     缺陷实现中 goroutine 仍阻塞在裸发送上。
//   - 然后开始消费直到 close:修复实现只会收到缓冲里的 256 行(取消瞬间已入队的全部);
//     缺陷实现因取消后仍在生产,收到的行数会超过 256。
//
// 退出/终止信号 = channel 被 close(goroutine 返回时 defer close(out))。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTailCancelWithFullQueue(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "app.log")

	// 先铺 300 行,超过 channel 缓冲 256,制造"下游不读必然阻塞"的前提
	big := strings.Repeat("line\n", 300)
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := New(p, 20*time.Millisecond)
	out, err := w.Tail(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// 不消费,给 goroutine 时间填满缓冲并阻塞在下一次发送上
	time.Sleep(300 * time.Millisecond)
	// 追加更多行:取消之后若生产仍在继续,这些行会进入计数,用于区分两种实现
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Repeat("more\n", 10)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	time.Sleep(200 * time.Millisecond)

	// 取消后不消费:修复实现此刻 goroutine 应已退出并 close(out)
	cancel()
	time.Sleep(500 * time.Millisecond)

	// 开始消费直到 close;总产出不得超过缓冲大小 256
	count := 0
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-out:
			if !ok {
				if count > 256 {
					t.Fatalf("取消后仍产出了 %d 行(缓冲上限 256):发送阻塞于满队列,取消未生效(A07)", count)
				}
				return // goroutine 退出,channel 已 close
			}
			count++
		case <-deadline:
			t.Fatal("ctx 取消后 3s 内 channel 未关闭:goroutine 泄漏(A07)")
		}
	}
}
