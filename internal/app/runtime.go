package app

// Runtime:一键 Lite 闭环的启动与关停(手册 §6.2)。
// 启动:配置验证→实例锁→目录→数据库迁移→规则/Runbook 校验→证据目录→任务恢复→workers→watcher。
// 关停:停采集→等待采集退出→停领取并取消在途→等待 workers→关闭 DB→释放锁。
// Lite 硬策略:零网络、无 Docker、有凭据也不外呼。

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"akira/internal/detector"
	"akira/internal/diagnosis"
	"akira/internal/executor"
	"akira/internal/metrics"
	"akira/internal/model"
	"akira/internal/runbook"
	"akira/internal/storage"
	"akira/internal/watcher"
)

// RuntimeOption 定制运行时装配(任务10:HTTP 传输层由 cmd 注入,app 不依赖具体框架)。
type RuntimeOption func(*Runtime)

// WithAPIHandlerFactory 注入 API 传输层工厂(Gin 等);nil 时回退 stdlib 仪表盘。
func WithAPIHandlerFactory(f func(cfg *Config, svc *PlatformService) http.Handler) RuntimeOption {
	return func(r *Runtime) { r.apiFactory = f }
}

// Runtime 是一个运行中的平台实例。
type Runtime struct {
	cfg      *Config
	creds    Credentials
	lock     *InstanceInfo
	release  func() error
	store    *storage.SQLiteStore
	eng      *diagnosis.Engine
	llmMode  string
	sched    *Scheduler
	notifier *Notifier
	detector *detector.HotEngine
	// recent 按来源缓存的最近采集文本行(任务2:K8s 来源快照使用,上限裁剪)
	recentMu sync.Mutex
	recent   map[string][]string
	logf     func(format string, args ...any)
	// metricsStop 关闭可选的 /metrics HTTP 端点(full + server.enabled;Lite 恒为 nil)
	metricsStop func()
	// apiFactory API 传输层工厂(任务10,cmd 注入);nil 回退 stdlib 仪表盘
	apiFactory func(cfg *Config, svc *PlatformService) http.Handler
}

// SetLogf 注入过程日志;未设置时静默。
func (r *Runtime) SetLogf(f func(format string, args ...any)) {
	r.logf = f
	r.sched.SetLogf(f)
}

func (r *Runtime) log(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
	}
}

// LLMMode 返回实际生效的 LLM 模式描述(验收:Lite 有凭据仍为 mock)。
func (r *Runtime) LLMMode() string { return r.llmMode }

// Health 区分"进程活跃"与"依赖就绪"(B07):进程在内存中即 Alive,
// DB/证据目录是独立就绪信号,不把二者混成一个布尔值。
type Health struct {
	Alive         bool
	DBReady       bool
	EvidenceReady bool
	Detail        string
}

// CheckHealth 探测依赖就绪;不修改运行态,可在任意时刻调用。
func (r *Runtime) CheckHealth() Health {
	h := Health{Alive: r != nil}
	if r == nil {
		h.Detail = "nil runtime"
		return h
	}
	if _, err := r.store.CountIncidentsByStatus(); err == nil {
		h.DBReady = true
	} else {
		h.Detail = "db not ready"
	}
	st, err := os.Stat(filepath.Join(r.cfg.DataDir(), "evidence"))
	if err == nil && st.IsDir() {
		h.EvidenceReady = true
	} else if h.Detail == "" {
		h.Detail = "evidence dir not ready"
	}
	return h
}

// StartRuntime 按 §6.2 启动序列装配运行时;任一必需组件失败按逆序释放并返回错误。
func StartRuntime(cfg *Config, creds Credentials, opts ...RuntimeOption) (*Runtime, error) {
	// 不改调用方传入的 *Config(同数据目录二次启动会并发读同一 cfg,直接改写是数据竞争);
	// 嵌套段均为值类型 struct,浅拷贝后改写 lite 兜底字段与调用方可见状态互不影响。
	if cfg.Mode == "lite" {
		cp := *cfg
		cp.LLM.Provider = "mock"
		cp.Executor.Type = "mock"
		cp.Server.Enabled = false
		cp.Notifications.WebhookURL = ""
		cp.Watch.K8s.Enabled = false
		cp.LLM.Embedding.Enabled = false
		cfg = &cp
	}

	dataDir := cfg.DataDir()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	evidenceDir := filepath.Join(dataDir, "evidence")
	if err := os.MkdirAll(evidenceDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建证据目录失败: %w", err)
	}
	// watcher 启动前就绪校验:日志文件必须存在(§6.2 全部必需组件就绪才 ready)
	for _, p := range cfg.WatchAbsPaths() {
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			return nil, fmt.Errorf("watch 日志文件不可用: %s", p)
		}
	}

	lock, release, err := AcquireInstanceLock(dataDir, cfg.StoragePath(), cfg.Mode == "lite")
	if err != nil {
		return nil, err
	}

	rt := &Runtime{cfg: cfg, creds: creds, lock: lock, release: release}
	for _, o := range opts {
		o(rt)
	}

	dbPath := cfg.StoragePath()
	store, err := storage.OpenPlatform(dbPath)
	if err != nil {
		_ = release()
		return nil, fmt.Errorf("打开平台库失败: %w", err)
	}
	rt.store = store

	// 规则校验:自定义规则为空时使用内置 Lite 规则集
	rules := cfg.Rules
	if len(rules) == 0 {
		rules = defaultLiteRules()
	}
	eng, err := detector.NewHotEngine(rules)
	if err != nil {
		_ = store.Close()
		_ = release()
		return nil, fmt.Errorf("规则编译失败: %w", err)
	}
	rt.detector = eng

	// 诊断引擎装配:full+real 缺凭据会直接报错,不静默降级为 mock
	llmMode := "mock"
	if cfg.Mode == "full" && cfg.LLM.Provider == "real" {
		llmMode = "real"
	}
	// D02:人工批准的 Runbook 候选并入检索语料;单个坏候选记录后跳过,不阻断启动
	var extraRunbooks []*runbook.Runbook
	if approved, errs := LoadApprovedRunbooks(store, 100); len(approved) > 0 || len(errs) > 0 {
		for _, e := range errs {
			rt.log("[runtime] 候选 runbook 加载失败: %s", e)
		}
		extraRunbooks = approved
	}
	diagEng, actualMode, err := Assemble(AssembleOptions{
		LLMMode:     llmMode,
		LLMBaseURL:  creds.BaseURL,
		LLMAPIKey:   creds.APIKey,
		LLMModel:    creds.Model,
		ExecMode:    cfg.Executor.Type,
		Image:       cfg.Executor.Image,
		EvidenceDir: evidenceDir,
		MatchScore:  0.2,
		MaxSteps:    8,

		EmbeddingEnabled: cfg.Mode == "full" && cfg.LLM.Embedding.Enabled,
		EmbeddingModel:   cfg.LLM.Embedding.Model,
		EmbeddingAlpha:   cfg.LLM.Embedding.Alpha,
		ExtraRunbooks:    extraRunbooks,
	})
	if err != nil {
		_ = store.Close()
		_ = release()
		return nil, fmt.Errorf("装配诊断引擎失败: %w", err)
	}
	rt.eng = diagEng
	rt.llmMode = actualMode

	// 任务恢复:回收过期租约,崩溃 worker 的任务回到队列
	if n, err := store.RecoverExpiredLeases(time.Now()); err != nil {
		_ = store.Close()
		_ = release()
		return nil, fmt.Errorf("任务恢复失败: %w", err)
	} else if n > 0 {
		rt.log("[runtime] 已回收 %d 个过期租约任务", n)
	}

	lease := time.Duration(cfg.DiagTimeoutSeconds())*time.Second + 30*time.Second
	// 任务3/4:执行器选择 —— Lite 一律 Native(Go 原生读快照,零进程派生);
	// Full 用 Docker,并按任务包装(TaskScopedExecutor:容器身份/清理/配置传递)
	var jobExec executor.Executor
	var dockerExec *executor.DockerExecutor
	if cfg.Mode == "lite" {
		jobExec = executor.NativeExecutor{}
	} else {
		dockerExec = &executor.DockerExecutor{
			MaxOut: int64(cfg.Executor.OutputLimitBytes),
			CPUs:   cfg.Executor.CPUs,
		}
	}
	rt.sched = NewScheduler(store, diagEng, SchedulerConfig{
		Mode:            cfg.Diagnosis.Mode,
		Workers:         cfg.DiagWorkers(),
		QueueCapacity:   cfg.DiagQueueCapacity(),
		Timeout:         time.Duration(cfg.DiagTimeoutSeconds()) * time.Second,
		MaxAttempts:     int64(cfg.DiagMaxAttempts()),
		Lease:           lease,
		Backoff:         5 * time.Second,
		AggregateWindow: time.Duration(cfg.Incident.AggregateWindowSeconds) * time.Second,
		SweepInterval:   time.Second,
		EvidenceRoot:    evidenceDir,
		Executor:        jobExec,
		Docker:          dockerExec,
		Image:           cfg.Executor.Image,
		StepTimeout:     time.Duration(cfg.Executor.CommandTimeoutSeconds) * time.Second,
		MaxLLMCalls:     int64(cfg.DiagMaxLLMCalls()),
		MaxToolCalls:    int64(cfg.DiagMaxToolCalls()),
		RatePerSec:      cfg.DiagRateLimitPerSec(),
		RateBurst:       cfg.DiagRateLimitBurst(),
		AlertOnDetect:   cfg.Notifications.AlertOnDetect,
	})

	// 孤立快照回收(任务2):未被任何任务引用且超过保留期的快照目录
	if inUse, err := store.SnapshotIDsInUse(); err == nil {
		if n := (&EvidenceService{Root: evidenceDir}).CleanupOrphans(inUse, 24*time.Hour); n > 0 {
			rt.log("[runtime] 已回收 %d 个孤立快照目录", n)
		}
	}

	lock.DbPath = dbPath
	rt.recent = map[string][]string{}
	// 通知发送器:Lite 无 webhook 渠道 → 只记账(suppressed);Full + webhook 才外发
	notifier := NewNotifier(store, NotifierConfig{
		WebhookURL: webhookURLIfEnabled(cfg),
		Timeout:    time.Duration(cfg.Notifications.TimeoutSeconds) * time.Second,
	})
	notifier.SetLogf(rt.logfOf())
	rt.notifier = notifier
	rt.sched.SetNotifier(notifier)

	// 可选 HTTP 端点:Lite 恒关闭(硬策略),full + server.enabled 才启动;
	// 同一端口承载 /metrics(指标)与 /(平台仪表盘 + REST)
	if cfg.Server.Enabled {
		mux := http.NewServeMux()
		mux.Handle("/metrics", metrics.Handler())
		// 任务10:API 传输层由 cmd 注入(Gin 等);未注入时回退 stdlib 仪表盘
		svc := NewPlatformService(store)
		var api http.Handler
		if rt.apiFactory != nil {
			api = rt.apiFactory(cfg, svc)
		} else {
			dash := NewDashboard(svc).SetAuth(cfg.Server.AuthToken, cfg.Server.ViewerToken)
			dash.Register(mux)
			api = http.HandlerFunc(dash.Index)
		}
		mux.Handle("/", api)
		ln, err := net.Listen("tcp", cfg.Server.Addr)
		if err != nil {
			_ = store.Close()
			_ = release()
			return nil, fmt.Errorf("启动 HTTP 端点失败: %w", err)
		}
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		rt.metricsStop = func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}
		rt.log("[runtime] 仪表盘/指标: http://%s/", cfg.Server.Addr)
	}
	rt.log("[runtime] ready mode=%s llm=%s executor=%s data=%s rules=%d watch=%d",
		cfg.Mode, actualMode, cfg.Executor.Type, dbPath, len(rules), len(cfg.Watch.Paths))
	return rt, nil
}

// webhookURLIfEnabled 任务7:通知外发需要 enabled 与 webhook_url 同时成立。
func webhookURLIfEnabled(cfg *Config) string {
	if cfg.Notifications.Enabled {
		return cfg.Notifications.WebhookURL
	}
	return ""
}

// logfOf 延迟取 logf(StartRuntime 阶段 SetLogf 尚未调用)。
func (r *Runtime) logfOf() func(format string, args ...any) {
	return func(format string, args ...any) { r.log(format, args...) }
}

// Run 阻塞运行:采集 → 检测 → 事件提交 → 调度诊断;
// ctx 取消或收到合法停止请求后按 §6.2 顺序优雅关停,返回 nil。
func (r *Runtime) Run(ctx context.Context) error {
	sctx, scancel := context.WithCancel(context.Background())
	defer scancel()
	wctx, wcancel := context.WithCancel(context.Background())
	defer wcancel()

	schedDone := make(chan error, 1)
	go func() { schedDone <- r.sched.Run(sctx) }()
	// 通知消费循环:终态事件 → pending 通知 → 发送/记账
	notifierDone := make(chan struct{})
	if r.notifier != nil {
		go func() {
			defer close(notifierDone)
			_ = r.notifier.Run(sctx)
		}()
	}

	// 采集:多文件行流合流(生产者关闭 channel,等待全部源退出的协调者关闭)
	// F01:合流携带行的源文件字节偏移,供大日志窗口对准触发行
	type taggedLine struct {
		path   string
		line   string
		offset int64
	}
	merged := make(chan taggedLine, 256)
	var tailers sync.WaitGroup
	tailErr := make(chan error, 1)
	for _, p := range r.cfg.WatchAbsPaths() {
		path := p
		tailers.Add(1)
		go func() {
			defer tailers.Done()
			w := watcher.NewWithOptions(path, time.Duration(r.cfg.Watch.PollIntervalMS)*time.Millisecond, int64(r.cfg.Watch.MaxLineBytes))
			ch, err := w.TailEvents(wctx, r.cfg.Watch.FromStart)
			if err != nil {
				select {
				case tailErr <- err:
				default:
				}
				return
			}
			for ev := range ch {
				select {
				case merged <- taggedLine{path: path, line: ev.Text, offset: ev.Offset}:
				case <-wctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		tailers.Wait()
		close(merged)
	}()
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		for tl := range merged {
			r.submitLine(tl.path, tl.line, tl.offset)
		}
	}()

	// K8s 采集(阶段7,可选):kubectl 只读拉取事件/Pod 状态,归一化后进同一检测管线
	k8sDone := make(chan struct{})
	if r.cfg.Watch.K8s.Enabled {
		source := "k8s://" + r.cfg.Watch.K8s.Namespace
		collector := NewK8sCollector(K8sCollectorConfig{
			Namespace:    r.cfg.Watch.K8s.Namespace,
			Context:      r.cfg.Watch.K8s.Context,
			PollInterval: time.Duration(r.cfg.Watch.K8s.PollIntervalMS) * time.Millisecond,
			SourceID:     source, // B10:行内来源与快照来源一致
		})
		collector.SetLogf(r.logfOf())
		go func() {
			defer close(k8sDone)
			_ = collector.Run(wctx, func(line string) { r.submitLine(source, line, 0) })
		}()
	}

	// 停止控制:轮询数据目录的停止请求(token 匹配才生效)
	stopCh := make(chan struct{})
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		for {
			select {
			case <-wctx.Done():
				return
			case <-poll.C:
				match, err := readStopRequest(r.cfg.DataDir(), r.lock)
				if err != nil {
					r.log("[runtime] 读取停止请求失败: %v", err)
					continue
				}
				if match {
					close(stopCh)
					return
				}
			}
		}
	}()

	select {
	case <-ctx.Done():
	case <-stopCh:
	case err := <-tailErr:
		// 采集启动失败:按逆序释放并返回错误
		wcancel()
		<-consumerDone
		scancel()
		if r.notifier != nil {
			select {
			case <-notifierDone:
			case <-time.After(5 * time.Second):
			}
		}
		<-schedDone
		_ = r.store.Close()
		_ = r.release()
		return fmt.Errorf("watch 启动失败: %v", err)
	}

	r.log("[runtime] 关停开始:停采集 → 等待在途任务 → 关闭存储 → 释放锁")
	// 1. 停采集,等待采集与消费退出
	wcancel()
	select {
	case <-consumerDone:
	case <-time.After(10 * time.Second):
		r.log("[runtime] 采集退出超时,强制继续")
	}
	if r.cfg.Watch.K8s.Enabled {
		select {
		case <-k8sDone:
		case <-time.After(10 * time.Second):
			r.log("[runtime] K8s 采集退出超时,强制继续")
		}
	}
	// 2. 停通知 → 停领取:调度器取消本实例在途任务并等待 workers 全部退出
	scancel()
	select {
	case <-notifierDone:
	case <-time.After(5 * time.Second):
		r.log("[runtime] 通知循环退出超时,强制继续")
	}
	<-schedDone
	// 3. 关闭 DB → 关闭指标端点 → 释放锁 → 清理停止请求
	if err := r.store.Close(); err != nil {
		r.log("[runtime] 关闭存储失败: %v", err)
	}
	if r.metricsStop != nil {
		r.metricsStop()
	}
	_ = r.release()
	clearStopRequest(r.cfg.DataDir())
	r.log("[runtime] 已停止")
	return nil
}

// submitLine 单行 → 规则检测 → 事件提交;数据库不可写时记录可观测状态(不静默)。
func (r *Runtime) submitLine(path, line string, byteOffset int64) {
	// D01:JSON 结构化日志行先归一化再检测;纯文本原样通过。
	line = NormalizeSourceLine(line)
	matches := r.detector.Match(line)
	if len(matches) == 0 {
		return
	}
	r.recentMu.Lock()
	buf := append(r.recent[path], line)
	if len(buf) > 50 {
		buf = buf[len(buf)-50:]
	}
	r.recent[path] = buf
	recent := append([]string(nil), buf...)
	r.recentMu.Unlock()

	for _, m := range matches {
		id, merged, err := r.sched.SubmitAlert(model.Alert{
			Time:       time.Now(),
			RuleID:     m.Rule.ID,
			Component:  m.Rule.Component,
			Severity:   m.Rule.Severity,
			Line:       line,
			File:       path,
			LineNo:     m.LineNo,
			ByteOffset: byteOffset, // F01:实时流由 watcher 提供触发行字节偏移
		}, recent)
		if err != nil {
			r.log("[runtime] 事件提交失败(采集暂停风险): rule=%s err=%v", m.Rule.ID, err)
			continue
		}
		if merged {
			r.log("[runtime] 事件归并: incident=%s rule=%s", id, m.Rule.ID)
		} else {
			r.log("[runtime] 新事件: incident=%s rule=%s severity=%s", id, m.Rule.ID, m.Rule.Severity)
		}
	}
}

// defaultLiteRules 内置 Lite 规则集:覆盖演示场景的常见运维症状。
func defaultLiteRules() []model.Rule {
	return []model.Rule{
		{ID: "disk_full", Pattern: `(?i)no space left on device|partition /\w+ usage \d{2}%`, Component: "disk", Severity: "critical", Suggestion: "确认增长源,清理过期数据或扩容,补 90% 水位告警"},
		{ID: "oom", Pattern: `(?i)out of memory|oomi?killed`, Component: "app", Severity: "critical", Suggestion: "区分泄漏与峰值,限制并发或调大限额"},
		{ID: "cert_expired", Pattern: `(?i)certificate (expired|verify failed)|x509`, Component: "tls", Severity: "critical", Suggestion: "轮换证书并加到期监控"},
		{ID: "http_5xx", Pattern: `(?i)\b50[0234]\b|upstream timed out`, Component: "gateway", Severity: "warning", Suggestion: "分面排查上游依赖与网关配置"},
		{ID: "panic", Pattern: `(?i)panic:`, Component: "app", Severity: "critical", Suggestion: "查看堆栈定位最近变更"},
	}
}
