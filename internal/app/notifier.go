package app

// Notifier:通知发送 worker(阶段6/7)。终态事件产生的 pending 通知在此消费:
// Full 模式接 webhook 发送器;Lite 无发送器,通知标 suppressed(记录保留,不外呼)。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"akira/internal/metrics"
	"akira/internal/storage"
)

// NotifierConfig 通知配置。
type NotifierConfig struct {
	WebhookURL     string        // 空 = 无发送器(仅记账)
	Timeout        time.Duration // 单次发送超时,默认 10s
	PollInterval   time.Duration // 待发轮询周期,默认 1s
	MaxPayloadText int           // 报告摘要截断长度,默认 300
	MaxAttempts    int64         // 最大投递尝试(B06),默认 3
	Backoff        time.Duration // 暂时失败退避(B06),默认 1s
}

// Notifier 是通知消费循环。
type Notifier struct {
	store *storage.SQLiteStore
	cfg   NotifierConfig
	http  *http.Client
	logf  func(format string, args ...any)
}

func NewNotifier(store *storage.SQLiteStore, cfg NotifierConfig) *Notifier {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Second
	}
	if cfg.MaxPayloadText <= 0 {
		cfg.MaxPayloadText = 300
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = time.Second
	}
	return &Notifier{
		store: store,
		cfg:   cfg,
		http:  &http.Client{Timeout: cfg.Timeout},
	}
}

// SetLogf 注入过程日志;未设置时静默。
func (n *Notifier) SetLogf(f func(format string, args ...any)) { n.logf = f }

func (n *Notifier) log(format string, args ...any) {
	if n.logf != nil {
		n.logf(format, args...)
	}
}

// Run 阻塞消费通知直到 ctx 取消;数据库不可写时记录错误后继续(下轮重试)。
func (n *Notifier) Run(ctx context.Context) error {
	ticker := time.NewTicker(n.cfg.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			n.drain(ctx)
		}
	}
}

func (n *Notifier) drain(ctx context.Context) {
	pending, err := n.store.PendingNotifications(32)
	if err != nil {
		n.log("[notifier] 读取待发通知失败: %v", err)
		return
	}
	for _, notice := range pending {
		if ctx.Err() != nil {
			return
		}
		n.deliver(ctx, notice)
	}
}

// finishNotice 写回终态并打点(B07);写回失败只记日志,不影响主诊断。
func (n *Notifier) finishNotice(id int64, status, errMsg string) error {
	err := n.store.FinishNotification(id, status, errMsg)
	if err == nil {
		metrics.PlatformNotificationsTotal.WithLabelValues(status).Inc()
	}
	return err
}

// failNotice 按错误可分性决定重试或终态(B06):暂时错误带退避重试,永久错误直接 failed。
func (n *Notifier) failNotice(notice *storage.Notification, errMsg string, retryable bool) {
	if retryable {
		if err := n.store.RetryNotification(notice.ID, errMsg, n.cfg.Backoff, n.cfg.MaxAttempts); err != nil {
			n.log("[notifier] 通知 %d 重试写回失败: %v", notice.ID, err)
		} else {
			n.log("[notifier] 通知 %d 将在退避后重试: %s", notice.ID, errMsg)
		}
		return
	}
	if err := n.finishNotice(notice.ID, storage.NotifyFailed, errMsg); err != nil {
		n.log("[notifier] 通知 %d 失败写回失败: %v", notice.ID, err)
	}
}

// deliver 单条通知投递:无发送器 → suppressed;发送成功/失败 → sent/failed/退避重试。
func (n *Notifier) deliver(ctx context.Context, notice *storage.Notification) {
	if n.cfg.WebhookURL == "" {
		// Lite 硬策略:无外部通知渠道,只记录,绝不外呼
		if err := n.finishNotice(notice.ID, storage.NotifySuppressed, "no channel configured (lite/off)"); err != nil {
			n.log("[notifier] 通知 %d 写回失败: %v", notice.ID, err)
		}
		return
	}
	body, err := json.Marshal(map[string]string{
		"incident_id": notice.IncidentID,
		"job_id":      notice.JobID,
		"payload":     truncateText(notice.Payload, n.cfg.MaxPayloadText),
	})
	if err != nil {
		n.failNotice(notice, err.Error(), false) // 序列化失败是永久错误
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		n.failNotice(notice, err.Error(), false) // 构造请求失败是永久错误
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		n.failNotice(notice, err.Error(), true) // 网络/超时是暂时错误
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		errMsg := fmt.Sprintf("webhook returned %d", resp.StatusCode)
		retryable := resp.StatusCode == 429 || resp.StatusCode >= 500
		n.failNotice(notice, errMsg, retryable) // 4xx 永久失败,429/5xx 重试
		return
	}
	if err := n.finishNotice(notice.ID, storage.NotifySent, ""); err != nil {
		n.log("[notifier] 通知 %d 写回失败: %v", notice.ID, err)
		return
	}
	// 通知时效观测:创建→成功投递的延迟(检测即告警模式下即"发现→知悉"延迟)
	metrics.PlatformNotifyDeliverySeconds.Observe(
		time.Since(time.UnixMilli(notice.CreatedMS)).Seconds())
	n.log("[notifier] 通知 %d 已发送 incident=%s", notice.ID, notice.IncidentID)
}

func truncateText(s string, max int) string {
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "..."
}
