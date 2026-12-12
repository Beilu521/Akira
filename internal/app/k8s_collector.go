package app

// K8s 采集器(阶段7独立里程碑)。
// 声明的真实可访问资源与权限:kubectl --namespace <ns> get events / get pods,
// 只读 get;依赖本机 kubeconfig 具备目标命名空间 events/pods 读权限。
// 输出归一化为日志行(带 K8S 前缀),交给既有规则检测管线;
// 不因存在 Runbook 就扩张产品能力 —— 不做 apply/delete/exec 类操作。

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// K8sCollectorConfig 采集器参数。
type K8sCollectorConfig struct {
	KubectlPath  string        // 默认 "kubectl";测试注入用
	Namespace    string        // 必填(默认 default)
	Context      string        // 空 = 当前 context
	PollInterval time.Duration // 默认 3s
	SourceID     string        // 来源身份(B10):默认 k8s://<namespace>,多来源同对象名不串案
}

// K8sCollector 轮询集群事件与 Pod 状态并产出归一化行。
type K8sCollector struct {
	cfg    K8sCollectorConfig
	runner func(ctx context.Context, args []string) (string, error)
	seen   map[string]bool
	logf   func(format string, args ...any)
}

func NewK8sCollector(cfg K8sCollectorConfig) *K8sCollector {
	if cfg.KubectlPath == "" {
		cfg.KubectlPath = "kubectl"
	}
	if cfg.Namespace == "" {
		cfg.Namespace = "default"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 3 * time.Second
	}
	if cfg.SourceID == "" {
		cfg.SourceID = "k8s://" + cfg.Namespace
	}
	return &K8sCollector{
		cfg:    cfg,
		runner: defaultKubectlRunner(cfg.KubectlPath),
		seen:   map[string]bool{},
	}
}

// SetLogf 注入过程日志;未设置时静默。
func (c *K8sCollector) SetLogf(f func(format string, args ...any)) { c.logf = f }

// SetRunner 注入命令执行器(测试用);生产默认 exec kubectl。
func (c *K8sCollector) SetRunner(f func(ctx context.Context, args []string) (string, error)) {
	c.runner = f
}

func (c *K8sCollector) log(format string, args ...any) {
	if c.logf != nil {
		c.logf(format, args...)
	}
}

// Resources 声明本采集器访问的资源与权限要求(与 docs/security.md 保持一致)。
func (c *K8sCollector) Resources() string {
	return "kubectl get events / get pods (只读;需要命名空间级 events/pods 读权限)"
}

func defaultKubectlRunner(path string) func(ctx context.Context, args []string) (string, error) {
	return func(ctx context.Context, args []string) (string, error) {
		out, err := exec.CommandContext(ctx, path, args...).Output()
		return string(out), err
	}
}

func (c *K8sCollector) args(extra ...string) []string {
	args := make([]string, 0, len(extra)+4)
	if c.cfg.Context != "" {
		args = append(args, "--context", c.cfg.Context)
	}
	args = append(args, "--namespace", c.cfg.Namespace, "--request-timeout=10s")
	return append(args, extra...)
}

// Run 阻塞轮询直到 ctx 取消;每轮先 events 后 pods,错误记录不中断循环。
func (c *K8sCollector) Run(ctx context.Context, emit func(line string)) error {
	ticker := time.NewTicker(c.cfg.PollInterval)
	defer ticker.Stop()
	for {
		// 先采一轮再等钟:启动即有数据,与 from_start 语义一致
		c.poll(ctx, emit)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (c *K8sCollector) poll(ctx context.Context, emit func(line string)) {
	if out, err := c.runner(ctx, c.args("get", "events", "-o", "json")); err == nil {
		c.emitEvents(out, emit)
	} else {
		c.log("[k8s] get events 失败: %v", err)
	}
	if out, err := c.runner(ctx, c.args("get", "pods", "-o", "json")); err == nil {
		c.emitPods(out, emit)
	} else {
		c.log("[k8s] get pods 失败: %v", err)
	}
	if len(c.seen) > 5000 {
		c.seen = map[string]bool{} // 防长期运行内存膨胀;清空代价是少量重复行,由事件指纹归并兜底
	}
}

func (c *K8sCollector) emitOnce(key, line string, emit func(string)) {
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	emit(line)
}

func (c *K8sCollector) emitEvents(out string, emit func(string)) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Type     string `json:"type"`
			Reason   string `json:"reason"`
			Message  string `json:"message"`
			Count    int    `json:"count"`
			LastTime string `json:"lastTimestamp"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		c.log("[k8s] events JSON 解析失败: %v", err)
		return
	}
	for _, ev := range list.Items {
		key := "ev:" + ev.Metadata.Name + "|" + ev.LastTime + "|" + ev.Reason
		line := fmt.Sprintf("K8S source=%s object=%s type=%s reason=%s count=%d: %s",
			c.cfg.SourceID, ev.Metadata.Name, ev.Type, ev.Reason, ev.Count, oneLineText(ev.Message, 200))
		c.emitOnce(key, line, emit)
	}
}

func (c *K8sCollector) emitPods(out string, emit func(string)) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Phase             string `json:"phase"`
				Reason            string `json:"reason"`
				ContainerStatuses []struct {
					Ready bool `json:"ready"`
					State struct {
						Waiting struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
						Terminated struct {
							Reason   string `json:"reason"`
							ExitCode int    `json:"exitCode"`
						} `json:"terminated"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		c.log("[k8s] pods JSON 解析失败: %v", err)
		return
	}
	for _, pod := range list.Items {
		for _, cs := range pod.Status.ContainerStatuses {
			if !cs.Ready && cs.State.Waiting.Reason != "" {
				key := "pod:" + pod.Metadata.Name + "|" + pod.Status.Phase + "|" + cs.State.Waiting.Reason
				line := fmt.Sprintf("K8S source=%s pod=%s phase=%s container waiting reason=%s",
					c.cfg.SourceID, pod.Metadata.Name, pod.Status.Phase, cs.State.Waiting.Reason)
				c.emitOnce(key, line, emit)
			}
			if cs.State.Terminated.Reason != "" && cs.State.Terminated.ExitCode != 0 {
				key := "pod:" + pod.Metadata.Name + "|" + cs.State.Terminated.Reason
				line := fmt.Sprintf("K8S source=%s pod=%s container terminated reason=%s exitCode=%d",
					c.cfg.SourceID, pod.Metadata.Name, cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
				c.emitOnce(key, line, emit)
			}
		}
		if pod.Status.Phase == "Failed" {
			key := "pod:" + pod.Metadata.Name + "|Failed"
			c.emitOnce(key, fmt.Sprintf("K8S source=%s pod=%s phase=Failed reason=%s", c.cfg.SourceID, pod.Metadata.Name, pod.Status.Reason), emit)
		}
	}
}

func oneLineText(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if rs := []rune(s); len(rs) > max {
		s = string(rs[:max]) + "..."
	}
	return s
}
