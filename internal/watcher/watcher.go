package watcher

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
)

// DefaultMaxLineBytes 半行缓冲默认上限(任务7:防止无换行长日志无限累积)。
const DefaultMaxLineBytes = 65536

// splitLines 把"上轮半行缓冲 + 本轮新读到的字节"切成完整行,
// 返回完整行列表与新的半行缓冲;数据里没有换行符 → 全部留作缓冲。
// 行尾的 \r 去掉(Windows CRLF 兼容);相邻 \n 产生空行,原样保留(与 tail 行为一致)。
// 半行缓冲超过 maxLineBytes 时强制截断为可观察的标记行,不无限累积(任务7)。
// 单独成纯函数:tail 状态机的核心切口必须可测 —— fuzz 用"重组还原输入"不变量轰炸它
func splitLines(pending, data string, maxLineBytes int64) (lines []string, newPending string) {
	events, np, _ := splitLinesPos(0, pending, data, maxLineBytes)
	if len(events) == 0 {
		return nil, np
	}
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Text)
	}
	return out, np
}

// LineEvent 是一行及其在源文件中的起始字节偏移(F01):
// 大日志的取证窗口由它对准触发告警的那一行,而不是盲取文件尾部。
type LineEvent struct {
	Text   string
	Offset int64
}

// splitLinesPos 是 splitLines 的带偏移版本(F01):
// pendingOffset 是 pending 半行在源文件中的起始偏移(pending 为空时等于本块起点),
// 返回每行的绝对起始偏移与新的半行及其偏移。
// 截断标记行的偏移按"原始行"推进 —— 标记替换不改变文件字节位置。
func splitLinesPos(pendingOffset int64, pending, data string, maxLineBytes int64) (events []LineEvent, newPending string, newPendingOffset int64) {
	combined := pending + data
	idx := strings.LastIndexByte(combined, '\n')
	if idx < 0 {
		if int64(len(combined)) > maxLineBytes {
			return []LineEvent{{Text: truncationMarker(len(combined)), Offset: pendingOffset}}, "", 0
		}
		return nil, combined, pendingOffset
	}
	cur := pendingOffset
	for _, raw := range strings.Split(combined[:idx], "\n") {
		ln := raw
		if int64(len(raw)) > maxLineBytes {
			ln = truncationMarker(len(raw))
		}
		events = append(events, LineEvent{Text: strings.TrimSuffix(ln, "\r"), Offset: cur})
		cur += int64(len(raw) + 1) // 按"原始行+换行"推进,截断替换不影响后续偏移
	}
	newPending = combined[idx+1:]
	if int64(len(newPending)) > maxLineBytes {
		events = append(events, LineEvent{Text: truncationMarker(len(newPending)), Offset: cur})
		newPending = ""
		return events, "", cur
	}
	return events, newPending, cur
}

// truncationMarker 超长行的可观察截断标记(带原始长度,便于排查)。
func truncationMarker(n int) string {
	return fmt.Sprintf("[line truncated: %d bytes exceeded max]", n)
}

// sendEvents 把一批带偏移的行送入输出队列(F01);语义与 sendLines 相同。
func sendEvents(ctx context.Context, out chan<- LineEvent, events []LineEvent) bool {
	for _, e := range events {
		select {
		case out <- e:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// sendLines 把一批行送入输出队列;ctx 取消时立即返回 false,调用方据此退出生产循环。
// 这是 A07 的修复点:发送永远不能脱离 ctx 的控制。
func sendLines(ctx context.Context, out chan<- string, lines []string) bool {
	for _, ln := range lines {
		select {
		case out <- ln:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// Watcher 轮询式 tail -f:像 tail -f 一样持续产出日志文件新增的行
//
// 设计取舍(计划书阶段4B):
//   - 先用轮询(ticker + stat),标准库实现、跨平台、好调试;性能不够再换 fsnotify
//   - 语义按 tail -F(跟随文件名):文件被轮转(rename 后新建)或 truncate 后,自动从头读新文件
//   - 只通过 channel 对外吐行,不关心谁消费 —— 职责单一,main 里接规则引擎还是接别的都行
type Watcher struct {
	path         string        // 要 tail 的日志文件
	interval     time.Duration // 轮询间隔
	maxLineBytes int64         // 单行/半行缓冲上限(<=0 取 DefaultMaxLineBytes)
}

// New 建一个 Watcher;interval <= 0 时兜底 500ms(计划书默认值)
func New(path string, interval time.Duration) *Watcher {
	return NewWithOptions(path, interval, 0)
}

// NewWithOptions 建一个带单行上限的 Watcher(任务7:配置 watch.max_line_bytes 真正生效)。
func NewWithOptions(path string, interval time.Duration, maxLineBytes int64) *Watcher {
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	if maxLineBytes <= 0 {
		maxLineBytes = DefaultMaxLineBytes
	}
	return &Watcher{path: path, interval: interval, maxLineBytes: maxLineBytes}
}

// Tail 开始跟随文件,返回只读行流;ctx 取消后 goroutine 退出并关闭 channel
// fromStart: true = 从文件头开始读(适合测试/复盘);false = 从当前末尾开始(经典 tail -f 语义)
// 只关心文本的调用方沿用本接口(F01);需要行位置用 TailEvents。
func (w *Watcher) Tail(ctx context.Context, fromStart bool) (<-chan string, error) {
	evs, err := w.TailEvents(ctx, fromStart)
	if err != nil {
		return nil, err
	}
	out := make(chan string, 256)
	go func() {
		defer close(out)
		for e := range evs {
			select {
			case out <- e.Text:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// TailEvents 开始跟随文件并返回"文本 + 源文件字节偏移"行流(F01):
// 大日志的取证窗口据此对准触发告警的那一行。其余语义与 Tail 一致。
func (w *Watcher) TailEvents(ctx context.Context, fromStart bool) (<-chan LineEvent, error) {
	// 启动前先确认文件存在,给调用方一个明确的错误
	// (运行中文件消失是轮转的正常场景,不算错,循环里会等它回来)
	if _, err := os.Stat(w.path); err != nil {
		return nil, fmt.Errorf("日志文件不可用: %w", err)
	}

	// 带缓冲:消费端(检测/分析)偶尔慢一点也不至于立刻阻塞
	out := make(chan LineEvent, 256)

	go func() {
		defer close(out)

		var offset int64        // 已读到的字节偏移量(轮询的核心状态)
		var pending string      // 半行缓冲:还没等到换行符的尾巴,等下一轮拼上
		var pendingOffset int64 // 半行在源文件中的起始偏移(F01);pending 为空时等于下一块起点
		var lastModAt time.Time // 上次读到内容时文件的修改时间(轮转识别用,零额外 IO)

		if !fromStart {
			if st, err := os.Stat(w.path); err == nil {
				offset = st.Size() // tail -f 语义:只要新写入的
			}
		}
		pendingOffset = offset

		var f *os.File
		defer func() {
			if f != nil {
				f.Close()
			}
		}()

		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				st, err := os.Stat(w.path)
				if err != nil {
					// 文件暂时不存在:典型是轮转工具刚 rename 旧文件、新文件还没建出来
					slog.Debug("watcher: stat 失败,等文件回来", "path", w.path, "err", err)
					lastModAt = time.Time{}
					if f != nil {
						f.Close()
						f = nil
					}
					offset = 0   // 文件回来后从头读(tail -F 语义)
					pending = "" // 旧文件的半行不属于新文件
					pendingOffset = 0
					continue
				}
				// B02 轮转识别:rename 后立即重建同名文件时,新文件大小可能 <= 旧 offset,
				// 且 Windows 下 os.SameFile 会误判为同一文件。用 stat 的修改时间判定:
				// 已读到末尾(size<=offset)但文件时间变了 → 是新文件,从头读(零额外 IO)。
				if st.Size() <= offset && !lastModAt.IsZero() && !st.ModTime().Equal(lastModAt) {
					slog.Debug("watcher: 轮转检测(文件时间变化,疑似重建)", "path", w.path, "oldOffset", offset)
					offset = 0
					pending = ""
					pendingOffset = 0
					if f != nil {
						f.Close()
						f = nil
					}
				}

				if f == nil {
					nf, err := os.Open(w.path)
					if err != nil {
						slog.Debug("watcher: 打开失败,下一轮重试", "path", w.path, "err", err)
						continue // 打不开(权限等),下一轮再试
					}
					f = nf
					if offset > st.Size() {
						offset = 0 // 新文件比记录的 offset 还小 → 轮转/重建,从头读
						pending = ""
						pendingOffset = 0
					}
				}

				if st.Size() < offset {
					// 文件变小 → 被 truncate(如 logrotate copytruncate),从头读
					offset = 0
					pending = "" // 截断后旧半行失效,避免拼进新文件首行(F01)
					pendingOffset = 0
				}

				if st.Size() == offset {
					continue // 没有新内容(连打开都不用,空转零成本)
				}

				// 单轮最多读 1MB:文件暴涨时分多轮追平,避免一次读爆内存
				want := st.Size() - offset
				if want > 1024*1024 {
					want = 1024 * 1024
				}
				buf := make([]byte, want)
				// ReadAt 从指定偏移读、不移动文件游标,轮询场景最省心
				n, err := f.ReadAt(buf, offset)
				// 读完即释放句柄:不锁日志文件 —— Windows 上长持句柄会挡住 rename,
				// 轮转工具直接失败;默认 500ms 轮询下每 tick 一次 open 的开销可忽略
				f.Close()
				f = nil
				if n > 0 {
					// F01:pending 为空时,combined 的起点就是本块起点
					if pending == "" {
						pendingOffset = offset
					}
					blockStart := offset
					offset += int64(n)
					var events []LineEvent
					events, pending, pendingOffset = splitLinesPos(pendingOffset, pending, string(buf[:n]), w.maxLineBytes)
					_ = blockStart
					// 发送必须可取消:满队列且下游停读时,裸发送会永远阻塞,
					// ctx.Done 永远轮不到 —— goroutine 泄漏(A07)
					if !sendEvents(ctx, out, events) {
						return
					}
					// 记录读到内容时的文件时间,供后续"看似到末尾"时识别轮转
					lastModAt = st.ModTime()
				}
				// ReadAt 读满 n==len(buf) 时 err==nil;提前到 EOF 才有 err,这里读的范围
				// 恰好是 [offset, size),理论上不会提前 EOF,其他错误下一轮重试即可
				if err != nil && err != io.EOF {
					slog.Debug("watcher: 读增量失败,下一轮重试", "path", w.path, "err", err)
					continue
				}
			}
		}
	}()

	return out, nil
}
