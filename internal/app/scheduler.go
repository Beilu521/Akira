package app

// Scheduler:可靠诊断调度(手册 §5.4/§7.5)。
// 提交路径:Incident+Job 同事务落库 → 非阻塞唤醒 channel(满则丢信号,任务留在数据库);
// 工作路径:条件领取 → 事务外执行 LLM/沙箱 → owner/attempt 校验写回 → 补扫器按时间兜底。
// 至少一次执行 + 幂等写回,不宣称对外部 LLM 的端到端 exactly-once。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"akira/internal/diagnosis"
	"akira/internal/executor"
	"akira/internal/llm"
	"akira/internal/metrics"
	"akira/internal/model"
	"akira/internal/storage"
)

// SchedulerConfig 调度参数(手册 §6.3 diagnosis 段)。
type SchedulerConfig struct {
	Mode            string        // 诊断模式: react | workflow | plan
	Workers         int           // 并发 worker 数(默认 1)
	QueueCapacity   int           // 唤醒 channel 容量(队满只丢信号,不丢任务)
	Timeout         time.Duration // 单次诊断总时限
	MaxAttempts     int64         // 最大尝试次数
	Lease           time.Duration // 任务租约时长(需大于心跳周期)
	Backoff         time.Duration // 可重试失败的再排延迟
	AggregateWindow time.Duration // 同指纹事件归并窗口
	SweepInterval   time.Duration // 补扫周期(租约恢复 + 到期兜底)
	EvidenceRoot    string        // 证据快照根目录(任务2:空 = 不启用快照校验)
	Executor        executor.Executor
	Docker          *executor.DockerExecutor // Full:任务级容器执行(任务4)
	Image           string                   // Full 模式容器镜像;Lite 忽略
	StepTimeout     time.Duration            // 单步动作时限(任务7)
	// A09 迭代:单次尝试预算(diagnosis.max_llm_calls/max_tool_calls);0 = 默认
	MaxLLMCalls  int64
	MaxToolCalls int64
	// 进程内令牌桶限流(诊断外部调用速率);0 = 不限流
	RatePerSec int
	RateBurst  int
	// 告警/诊断解耦:事件持久化成功立即发"已检测"通知(默认 false)
	AlertOnDetect bool
}

// Scheduler 依赖注入的调度器。
type Scheduler struct {
	store *storage.SQLiteStore
	eng   *diagnosis.Engine
	cfg   SchedulerConfig
	owner string
	wake  chan struct{}
	wg    sync.WaitGroup
	logf  func(format string, args ...any)
	// validateReport 旧版可选校验器(手册 §8.5),仅为兼容注入 API 保留。
	// A01 起新平台任务的发布决策只走 PublishReportForSet 唯一门槛,
	// 该字段不参与写回,避免"注入了却不生效"或借它重建成功旁路。
	validateReport func(diagnosis.Report) []string
	// notifier 可选通知发送器(阶段7):终态事件产生通知流水;nil 时不产生
	notifier *Notifier
	// evidence 快照服务(任务2):Job.SnapshotID 的加载与校验
	evidence *EvidenceService
	// executor/image 任务级执行器(任务3):lite→NativeExecutor
	executor executor.Executor
	// docker 非 nil 时按任务包装 TaskScopedExecutor(任务4:容器身份/清理)
	docker *executor.DockerExecutor
	image  string
	// stepTimeout 单步动作时限(任务7:executor.command_timeout_seconds 传递)
	stepTimeout time.Duration
	// A09 迭代:单次尝试预算(配置 diagnosis.max_llm_calls/max_tool_calls;0 = 默认 8/16)
	maxLLMCalls, maxToolCalls int64
	// 进程内令牌桶限流(诊断外部调用速率);0 = 不限流
	ratePerSec, rateBurst int
	alertOnDetect         bool
}

// NewScheduler 构造调度器;owner 标识本实例(租约与取消都按 owner 隔离)。
func NewScheduler(store *storage.SQLiteStore, eng *diagnosis.Engine, cfg SchedulerConfig) *Scheduler {
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if cfg.QueueCapacity <= 0 {
		cfg.QueueCapacity = 64
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 120 * time.Second
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 60 * time.Second
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = 5 * time.Second
	}
	if cfg.AggregateWindow <= 0 {
		cfg.AggregateWindow = 2 * time.Second
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = time.Second
	}
	host, _ := os.Hostname()
	s := &Scheduler{
		store: store,
		eng:   eng,
		cfg:   cfg,
		owner: fmt.Sprintf("%s-%d", host, os.Getpid()),
		wake:  make(chan struct{}, cfg.QueueCapacity),
	}
	if cfg.EvidenceRoot != "" {
		s.evidence = &EvidenceService{Root: cfg.EvidenceRoot}
	}
	s.executor = cfg.Executor
	s.docker = cfg.Docker
	s.image = cfg.Image
	s.stepTimeout = cfg.StepTimeout
	if cfg.MaxLLMCalls > 0 {
		s.maxLLMCalls = cfg.MaxLLMCalls
	}
	if cfg.MaxToolCalls > 0 {
		s.maxToolCalls = cfg.MaxToolCalls
	}
	s.ratePerSec, s.rateBurst = cfg.RatePerSec, cfg.RateBurst
	s.alertOnDetect = cfg.AlertOnDetect
	s.ratePerSec, s.rateBurst = cfg.RatePerSec, cfg.RateBurst
	return s
}

// SetLogf 注入过程日志;未设置时静默。
func (s *Scheduler) SetLogf(f func(format string, args ...any)) { s.logf = f }

// SetReportValidator 注入报告校验器;校验失败 → needs_review(带受限副本),不阻断主链路。
func (s *Scheduler) SetReportValidator(f func(diagnosis.Report) []string) { s.validateReport = f }

// SetNotifier 注入通知发送器;终态(succeeded/failed/needs_review)产生通知流水。
func (s *Scheduler) SetNotifier(n *Notifier) { s.notifier = n }

// notifyTerminal 终态落库成功后创建通知;通知创建失败不回滚诊断结果,只记录。
func (s *Scheduler) notifyTerminal(job *model.Job, status, payload string) {
	if s.notifier == nil {
		return
	}
	// B05:外发通知的载荷统一脱敏(邮箱/IP/凭据),原报告与证据留在受控库/快照。
	safePayload := RedactForModel(payload)
	if _, err := s.store.CreateNotification(job.IncidentID, job.ID, "webhook", safePayload); err != nil {
		s.log("[scheduler] 通知创建失败 incident=%s job=%s: %v", job.IncidentID, job.ID, err)
	}
}

func (s *Scheduler) log(format string, args ...any) {
	if s.logf != nil {
		s.logf(format, args...)
	}
}

// Wake 非阻塞唤醒一个 worker;channel 满时丢弃信号 —— 任务已在数据库,补扫器会兜底。
func (s *Scheduler) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run 阻塞运行:启动 workers 与补扫器,ctx 取消后停领取、取消在途任务、等待全部退出。
func (s *Scheduler) Run(ctx context.Context) error {
	// 重启/接管前先回收过期租约(手册 §5.4):崩溃 worker 的任务回到队列
	if _, err := s.store.RecoverExpiredLeases(time.Now()); err != nil {
		s.log("[scheduler] 启动租约恢复失败: %v", err)
	}
	sweep := time.NewTicker(s.cfg.SweepInterval)
	defer sweep.Stop()
	sweepC := make(chan struct{})
	sweepDone := make(chan struct{})
	go func() {
		defer close(sweepDone)
		for {
			select {
			case <-ctx.Done():
				return // 任务7:补扫器必须随 ctx 退出,不遗留阻塞协程
			case <-sweep.C:
				if _, err := s.store.RecoverExpiredLeases(time.Now()); err != nil {
					s.log("[scheduler] 租约恢复失败: %v", err)
				}
				// 积压可观测:排队深度与最老任务等待时长(sweep 周期刷新)
				if depth, oldest, err := s.store.QueueStats(time.Now()); err == nil {
					metrics.PlatformQueueDepth.Set(float64(depth))
					metrics.PlatformOldestJobWaitSeconds.Set(oldest)
				}
				select {
				case sweepC <- struct{}{}:
				default:
				}
			}
		}
	}()

	for i := 0; i < s.cfg.Workers; i++ {
		s.wg.Add(1)
		go s.worker(ctx, sweepC)
	}

	<-ctx.Done()
	// 停止顺序:停领取(worker 退出循环)→ 取消本实例在途任务 → 等待退出
	s.CancelInFlight()
	s.wg.Wait()
	<-sweepDone // 任务7:补扫器退出后才返回,不留阻塞协程
	return ctx.Err()
}

// CancelInFlight 取消本实例 owner 的全部在途任务(数据库不可写时返回错误,不静默)。
func (s *Scheduler) CancelInFlight() (int64, error) {
	return s.store.CancelOwnerJobs(s.owner)
}

func (s *Scheduler) worker(ctx context.Context, sweepC <-chan struct{}) {
	defer s.wg.Done()
	for ctx.Err() == nil {
		job, err := s.store.ClaimJob(s.owner, time.Now(), s.cfg.Lease)
		switch {
		case err == nil:
			s.execute(ctx, job)
		case errors.Is(err, storage.ErrNoJob):
			select {
			case <-ctx.Done():
			case <-s.wake:
			case <-sweepC:
			}
		default:
			s.log("[scheduler] 领取失败,稍后重试: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

// execute 事务外执行诊断,结果经 owner/attempt 校验写回。
func (s *Scheduler) execute(ctx context.Context, job *model.Job) {
	// 限流器跨任务共享:scheduler 单实例,所有 worker 的引擎引用同一令牌桶
	sharedLimiter := diagnosis.NewCallLimiter(s.ratePerSec, s.rateBurst)
	jobCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()

	inc, err := s.store.GetIncident(job.IncidentID)
	if err != nil {
		s.log("[scheduler] job %s 事件缺失: %v", job.ID, err)
		_ = s.store.FailJob(job.ID, s.owner, job.Attempt, "incident_missing", false, 0, s.cfg.MaxAttempts, time.Now())
		return
	}
	// 任务2:快照绑定校验 —— 旧任务/绑定缺失不伪造成功;快照不可读同罪
	if s.evidence == nil || job.SnapshotID == "" {
		s.log("[scheduler] job %s 无证据快照绑定,标记 evidence_missing", job.ID)
		_ = s.store.FailJob(job.ID, s.owner, job.Attempt, "evidence_missing", false, 0, s.cfg.MaxAttempts, time.Now())
		metrics.PlatformIncidentsTotal.WithLabelValues("failed").Inc()
		return
	}
	set, err := s.evidence.Load(job.SnapshotID)
	if err != nil {
		s.log("[scheduler] job %s 快照不可读: %v", job.ID, err)
		_ = s.store.FailJob(job.ID, s.owner, job.Attempt, "evidence_load_failed", false, 0, s.cfg.MaxAttempts, time.Now())
		metrics.PlatformIncidentsTotal.WithLabelValues("failed").Inc()
		return
	}
	// 任务3/4:任务级执行器 —— Full 走 TaskScopedExecutor(容器身份 + 清理),
	// Lite 走 Native;不同任务的容器名/label 互不冲突
	var ex executor.Executor = s.executor
	if s.docker != nil {
		ex = executor.NewTaskScopedExecutor(*s.docker, job.ID, job.Attempt)
	}
	stepTimeout := time.Duration(0)
	if s.stepTimeout > 0 && s.stepTimeout < s.cfg.Timeout {
		stepTimeout = s.stepTimeout
	}
	jobEng, err := BuildJobEngine(s.eng, *job, set, ex, s.image, WithStepTimeout(stepTimeout))
	if err != nil {
		s.log("[scheduler] job %s 任务引擎构建失败: %v", job.ID, err)
		_ = s.store.FailJob(job.ID, s.owner, job.Attempt, "job_engine_failed", false, 0, s.cfg.MaxAttempts, time.Now())
		metrics.PlatformIncidentsTotal.WithLabelValues("failed").Inc()
		return
	}
	// A09 迭代:把配置的调用预算注入任务引擎(所有模式共用)
	jobEng.Budget = diagnosis.Budget{MaxLLMCalls: s.maxLLMCalls, MaxToolCalls: s.maxToolCalls}
	// 限流:各 worker 的引擎共享 scheduler 级令牌桶(nil = 不限流)
	jobEng.Limiter = sharedLimiter
	dAlert := diagnosis.Alert{
		ID:       inc.ID,
		Severity: inc.Severity,
		Title:    aliasSource(inc.SourceID) + ": " + RedactForModel(inc.Title), // 模型只见稳定别名,不见宿主路径(任务8:脱敏)
		Detail:   RedactForModel(inc.Title),
		Time:     time.UnixMilli(inc.LastSeenMS).UTC().Format(time.RFC3339),
	}
	start := time.Now()
	res, m, err := jobEng.Diagnose(jobCtx, s.cfg.Mode, dAlert)
	dur := time.Since(start)
	if err != nil {
		code, retryable := classifyDiagError(err)
		terminal := !retryable || job.Attempt >= s.cfg.MaxAttempts
		status := "failed"
		if !terminal {
			status = "retry_wait"
		}
		s.log("[scheduler] job %s attempt %d 失败(%s, %v): %v", job.ID, job.Attempt, code, retryable, err)
		if ferr := s.store.FailJob(job.ID, s.owner, job.Attempt, code, retryable, s.cfg.Backoff, s.cfg.MaxAttempts, time.Now()); ferr != nil {
			s.log("[scheduler] job %s 失败写回被拒: %v", job.ID, ferr)
			return
		}
		metrics.PlatformIncidentsTotal.WithLabelValues(status).Inc()
		if status == "retry_wait" {
			// B07:高基数错误码不进指标,归到有限类别
			kind := "other"
			if strings.HasPrefix(code, "llm_") {
				kind = "llm"
			} else if strings.HasPrefix(code, "runner_") {
				kind = "runner"
			}
			metrics.PlatformRetriesTotal.WithLabelValues(kind).Inc()
		}
		if status == "failed" {
			s.notifyTerminal(job, "failed", fmt.Sprintf(`{"status":"failed","error_code":%q}`, code))
		}
		return
	}
	// 任务9:反思台账 —— 评估-反思-下一轮使用的可追溯记录(写失败仅记录,不影响诊断结果)
	if res.Reflection != nil {
		if err := s.store.SaveReflection(job.ID, job.Attempt, job.SnapshotID, 1,
			res.Reflection.FailureKind, res.Reflection.MissingEvidence,
			res.Reflection.NextChecks, res.Reflection.AvoidActions, res.ReflectionUsed); err != nil {
			s.log("[scheduler] job %s 反思记录写库失败: %v", job.ID, err)
		}
	}
	// A01:唯一发布门槛 —— 合规草稿 + 本任务快照校验通过才写 succeeded;
	// 自由文本/无效 JSON/旧字符串引用/空引用/耗尽回退/伪造引用一律 needs_review,
	// 不再存在旧的"无草稿即 schema1 成功"旁路。
	decision := PublishReportForSet(res, set, jobEng.ReadLedger)
	validation := decision.Reason
	if len(decision.Issues) > 0 {
		validation = decision.Reason + ": " + strings.Join(decision.Issues, "; ")
	}
	validation = diagnosis.BoundText(validation, 500) // F03:validation 列同样有界
	if !decision.CanPublish {
		if nerr := s.store.NeedsReviewJob(job.ID, s.owner, job.Attempt, decision.Payload, validation); nerr != nil {
			s.log("[scheduler] job %s needs_review 写回被拒: %v", job.ID, nerr)
			return
		}
		s.recordMetrics("needs_review", m, dur)
		s.notifyTerminal(job, "needs_review", decision.Payload)
		s.log("[scheduler] job %s needs_review: %s", job.ID, validation)
		return
	}
	if cerr := s.store.CompleteJob(job.ID, s.owner, job.Attempt, int64(decision.SchemaVersion), decision.Payload); cerr != nil {
		s.log("[scheduler] job %s 完成写回被拒(迟到结果): %v", job.ID, cerr)
		return
	}
	s.recordMetrics("succeeded", m, dur)
	s.notifyTerminal(job, "succeeded", decision.Payload)
	s.log("[scheduler] job %s succeeded mode=%s llm=%d tools=%d steps=%d refs=%d 耗时=%s",
		job.ID, res.Mode, m.LLMCalls.Load(), m.ToolCalls.Load(), m.Steps.Load(), decision.RefCount, dur.Round(time.Millisecond))
}

// recordMetrics 打点:诊断耗时分布、LLM 调用计数、事件终态计数。
func (s *Scheduler) recordMetrics(result string, m *diagnosis.Metrics, dur time.Duration) {
	metrics.PlatformDiagnosisDuration.WithLabelValues(s.cfg.Mode, result).Observe(dur.Seconds())
	metrics.PlatformLLMCallsTotal.WithLabelValues(s.cfg.Mode).Add(float64(m.LLMCalls.Load()))
	metrics.PlatformToolCallsTotal.WithLabelValues(s.cfg.Mode).Add(float64(m.ToolCalls.Load()))
	metrics.PlatformIncidentsTotal.WithLabelValues(result).Inc()
}

// classifyDiagError 把诊断错误分类为错误码与可重试性:
// LLM 5xx/429 与临时 Docker 不可用可重试;超时、取消、政策拒绝、参数错误不重试。
func classifyDiagError(err error) (code string, retryable bool) {
	var apiErr *llm.APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("llm_%d", apiErr.StatusCode), apiErr.Retryable()
	}
	var rf *executor.RunnerFailureError
	if errors.As(err, &rf) {
		return fmt.Sprintf("runner_%d", rf.Code), true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", false
	}
	if errors.Is(err, context.Canceled) {
		return "canceled", false
	}
	return "internal", false
}
