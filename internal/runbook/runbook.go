// Package runbook 是诊断库的剧本与检索语料:内置只读条目 + 进程内词袋检索。
// 本库不解析 flags、不读取环境变量、不调用 os.Exit。
package runbook

import (
	"fmt"
	"regexp"
	"sync"

	"akira-reference/internal/model"
)

// Step 是 runbook checklist 中的一个确定性步骤(任务3:白名单动作结构,不再有自由命令)。
type Step struct {
	Name     string              // 步骤目的,出现在日志与报告中
	Action   model.AllowedAction // 白名单动作
	Pattern  string              // search/count 的正则(已过 ValidatePattern 子集校验)
	MaxLines int                 // tail 行数
	Target   string              // 证据相对名;空 = 单条目时自动解析
	Evidence string              // 正则;匹配的输出行记为证据
	re       *regexp.Regexp
}

// EvidenceRE 返回编译后的证据提取正则;无正则步骤返回 nil。
func (s *Step) EvidenceRE() *regexp.Regexp { return s.re }

// ActionRequest 组装为共享协议请求;evidenceID 由任务上下文解析(模型不指定路径)。
func (s *Step) ActionRequest(evidenceID string) model.ActionRequest {
	maxLines := s.MaxLines
	if maxLines <= 0 {
		maxLines = model.DefaultActionLines
	}
	return model.ActionRequest{
		Action:     s.Action,
		EvidenceID: evidenceID,
		Pattern:    s.Pattern,
		MaxLines:   maxLines,
	}
}

// Runbook 是一类已知告警的标准处置程序。
// 带 Steps 的条目是可执行 workflow;其余为纯知识条目,
// 其 Guidance 会在 plan 模式作为检索提示注入。
// D06:Preconditions/Impact/Rollback 支撑人工修复预案(带依据、前置条件与影响范围)。
type Runbook struct {
	ID       string
	Title    string
	Keywords []string
	Steps    []Step
	Guidance string
	// 人工预案字段(D06):运维者按此独立核对,平台只诊断与记账,不自动执行。
	Preconditions string // 执行前必须确认的条件(如"已确认分区只读且容量确实不足")
	Impact        string // 影响范围(如"清理缓存影响 5 分钟内的缓存命中率")
	Rollback      string // 回滚步骤(如"扩容后缩容需先迁移数据;清理前保留备份目录")
}

var (
	defaultsOnce sync.Once
	defaults     []*Runbook
)

// Defaults 返回内置只读语料(首次调用统一编译证据正则;
// 静态语料有错属编程期错误,直接 panic,不进入运行时路径)。
func Defaults() []*Runbook {
	defaultsOnce.Do(buildDefaults)
	return defaults
}

func buildDefaults() {
	defaults = []*Runbook{
		{ID: "rb-disk-full", Title: "数据盘空间耗尽",
			Keywords: []string{"磁盘", "分区", "使用率", "容量", "写满", "disk", "space", "data", "no space left"},
			Steps: []Step{
				{Name: "扫描磁盘相关错误", Action: model.ActionSearchLines, Pattern: "error|panic|no space", Evidence: `(?i)no space|error|disk`},
				{Name: "查看最新日志尾部", Action: model.ActionTailLines, MaxLines: 5, Evidence: `(?i)usage|error|warn`},
			},
			Guidance:      "确认增长源(日志/缓存/临时文件);处置顺序:清理过期数据 -> 扩容 -> 补 90% 水位告警。",
			Preconditions: "已确认分区容量与增长源(快照证据可核对);清理目标有近期备份;非业务高峰。",
			Impact:        "清理缓存降低 5-10 分钟命中率;扩容需挂载新盘,不影响在线进程。",
			Rollback:      "清理前保留待删目录清单;扩容不可逆,回滚=从备份恢复数据目录。"},
		{ID: "rb-oom", Title: "进程内存溢出 OOM",
			Keywords: []string{"oom", "killed", "memory", "内存", "溢出", "泄漏"},
			Steps: []Step{
				{Name: "扫描 OOM 与内存告警日志", Action: model.ActionSearchLines, Pattern: "oom|out of memory|killed", Evidence: `(?i)oom|memory|killed`},
			},
			Guidance:      "区分持续增长(泄漏)与瞬时峰值;处置:限制并发/调大限额 -> 修泄漏 -> 补内存告警。",
			Preconditions: "已确认 OOM 进程与内存限额(快照证据);限额调整需评估业务并发峰值。",
			Impact:        "调大内存限额影响同节点其它容器配额;限流影响并发吞吐。",
			Rollback:      "限额可回调;限流参数记录原值即可回滚;泄漏修复需回滚代码版本。"},
		{ID: "rb-cert-expiry", Title: "证书过期",
			Keywords: []string{"证书", "cert", "tls", "ssl", "过期", "handshake"},
			Steps: []Step{
				{Name: "扫描证书相关错误", Action: model.ActionSearchLines, Pattern: "certificate|expired|x509|handshake", Evidence: `(?i)certificate|expired|x509`},
			},
			Guidance:      "确认到期域名与证书链;处置:轮换证书 -> 加 30 天到期监控。",
			Preconditions: "已确认过期域名与新证书可用(openssl x509 -noout -dates);私钥权限就绪。",
			Impact:        "轮换过程秒级连接中断;配置错误的证书会扩大故障面。",
			Rollback:      "旧证书文件保留 30 天,回滚=恢复旧路径并 reload 网关。"},
		{ID: "rb-5xx", Title: "服务 5xx 错误率升高",
			Keywords: []string{"5xx", "502", "503", "504", "http", "错误率", "网关"},
			Guidance: "分面排查:上游依赖 / 网关超时配置 / 本机 panic 与连接池;502 偏后端挂,504 偏超时。"},
		{ID: "rb-crashloop", Title: "容器反复重启 CrashLoopBackOff",
			Keywords: []string{"crashloop", "backoff", "crash", "重启", "崩溃"},
			Guidance: "看上次退出码与 OOMKilled 标记;常见根因:配置错误、依赖不可达、启动资源不足。"},
		{ID: "rb-conn-pool", Title: "连接池耗尽",
			Keywords: []string{"连接池", "connection", "pool", "timeout", "borrow"},
			Guidance: "慢查询或下游变慢导致归还变慢;处置:定位慢请求 -> 临时扩池 -> 加池水位指标。"},
		{ID: "rb-slow-query", Title: "数据库慢查询",
			Keywords: []string{"慢查询", "slow", "query", "mysql", "索引", "执行计划"},
			Guidance: "explain 确认是否走索引;高频慢 SQL 优先加索引或改写,避免线上大事务。"},
		{ID: "rb-kafka-lag", Title: "消息消费积压",
			Keywords: []string{"kafka", "lag", "积压", "消费", "滞后", "queue"},
			Guidance: "区分生产突增与消费能力下降;处置:扩消费者 -> 查消费线程阻塞 -> 评估分区数。"},
		{ID: "rb-redis-mem", Title: "Redis 内存满/淘汰",
			Keywords: []string{"redis", "eviction", "淘汰", "内存", "mem"},
			Guidance: "查 used_memory 与 maxmemory 差值;确认淘汰策略符合业务预期,警惕大 key。"},
		{ID: "rb-dns-fail", Title: "域名解析失败",
			Keywords: []string{"dns", "解析", "域名", "resolve", "lookup"},
			Guidance: "分级排查:应用缓存 -> 节点 resolv.conf -> 上游 DNS;常见是 CoreDNS 或上游故障。"},
		{ID: "rb-time-drift", Title: "时钟漂移",
			Keywords: []string{"时钟", "ntp", "drift", "时间同步", "clock"},
			Guidance: "漂移破坏分布式锁与证书校验;检查 chrony/ntp 上游可达性。"},
		{ID: "rb-inode-full", Title: "inode 耗尽",
			Keywords: []string{"inode", "文件数", "小文件"},
			Guidance: "df -i 与 df -h 区分;通常是会话文件或临时碎片未清理。"},
		{ID: "rb-pod-pending", Title: "Pod 调度失败 Pending",
			Keywords: []string{"pending", "调度", "pod", "资源不足", "亲和"},
			Guidance: "describe 看 Events:资源不足/亲和冲突/污点容忍/PVC 绑定失败。"},
		{ID: "rb-node-notready", Title: "节点 NotReady",
			Keywords: []string{"notready", "节点", "kubelet", "not ready"},
			Guidance: "查 kubelet 状态与心跳;常见:容器运行时故障、磁盘压力、网络分区。"},
		{ID: "rb-gc-pause", Title: "GC 停顿升高",
			Keywords: []string{"gc", "停顿", "pause", "p99"},
			Guidance: "看分配速率与存活集大小;停顿突增常伴随大对象或缓存膨胀。"},
		{ID: "rb-rate-limit", Title: "限流触发",
			Keywords: []string{"限流", "rate", "limit", "429", "throttle"},
			Guidance: "确认触发方(网关/下游)与配额;突发流量申请配额或扩容。"},
	}
	for i := range defaults {
		for j := range defaults[i].Steps {
			s := &defaults[i].Steps[j]
			if s.Evidence == "" {
				continue
			}
			re, err := regexp.Compile(s.Evidence)
			if err != nil {
				panic(fmt.Sprintf("runbook %s step %d: invalid evidence regex: %v", defaults[i].ID, j, err))
			}
			s.re = re
		}
	}
}

// CompileSteps 编译本条目的证据提取正则(D02:候选条目从存储构造时 re 为 nil)。
// 坏正则返回错误,由调用方决定拒绝该候选,不 panic。
func (rb *Runbook) CompileSteps() error {
	for j := range rb.Steps {
		if rb.Steps[j].Evidence != "" && rb.Steps[j].re == nil {
			re, err := regexp.Compile(rb.Steps[j].Evidence)
			if err != nil {
				return fmt.Errorf("runbook %s step %d evidence 正则非法: %w", rb.ID, j, err)
			}
			rb.Steps[j].re = re
		}
	}
	return nil
}

// Validate 运行前校验 Runbook 语料(C03):重复 ID、缺必填、非法白名单动作、
// 非法 pattern 与坏 evidence 正则都返回明确问题,不进入运行时才发现。
// 纯知识条目(无 Steps)合法,但必须有 Title 或 Guidance 之一。
func Validate(rbs []*Runbook) []string {
	var issues []string
	seen := map[string]bool{}
	for i, rb := range rbs {
		if rb == nil {
			issues = append(issues, fmt.Sprintf("runbook[%d] 为 nil", i))
			continue
		}
		if rb.ID == "" {
			issues = append(issues, fmt.Sprintf("runbook[%d] 缺少 ID", i))
		} else if seen[rb.ID] {
			issues = append(issues, fmt.Sprintf("runbook ID 重复: %s", rb.ID))
		}
		seen[rb.ID] = true
		if rb.Title == "" {
			issues = append(issues, fmt.Sprintf("runbook %s 缺少 Title", rb.ID))
		}
		if len(rb.Steps) == 0 && rb.Guidance == "" {
			issues = append(issues, fmt.Sprintf("runbook %s 既无 Steps 也无 Guidance", rb.ID))
		}
		for j, s := range rb.Steps {
			if s.Name == "" {
				issues = append(issues, fmt.Sprintf("runbook %s step %d 缺少 Name", rb.ID, j))
			}
			switch s.Action {
			case model.ActionSearchLines, model.ActionTailLines, model.ActionCountLines, model.ActionListEvidence:
			default:
				issues = append(issues, fmt.Sprintf("runbook %s step %d 非法动作: %q", rb.ID, j, s.Action))
			}
			if s.Pattern != "" {
				if err := model.ValidatePattern(s.Pattern); err != nil {
					issues = append(issues, fmt.Sprintf("runbook %s step %d pattern 非法: %v", rb.ID, j, err))
				}
			}
			if s.Evidence != "" {
				if _, err := regexp.Compile(s.Evidence); err != nil {
					issues = append(issues, fmt.Sprintf("runbook %s step %d evidence 正则非法: %v", rb.ID, j, err))
				}
			}
		}
	}
	return issues
}
