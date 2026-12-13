package app

// 平台 HTTP 仪表盘(阶段7):内嵌单页 + 只读 REST + 审批提交。
// 地址由 config server.addr 提供,生产建议仅绑定 127.0.0.1;
// 只读接口不暴露任何执行能力,审批只记账不触发修复动作。

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// Dashboard 是 stdlib 版仪表盘 HTTP 层(任务10:业务实现抽到 PlatformService,
// 与 Gin 传输层共用同一服务实现与 URL 合同)。
type Dashboard struct {
	svc *PlatformService
	// D03:分级访问令牌 —— operator 可查询+审批,viewer 仅查询;都空 = 不认证(回环场景)。
	authOperator string
	authViewer   string
}

func NewDashboard(svc *PlatformService) *Dashboard {
	return &Dashboard{svc: svc}
}

// SetAuth 配置分级令牌(D03);Gin 与 stdlib 两条传输共用同一策略。
func (d *Dashboard) SetAuth(operatorToken, viewerToken string) *Dashboard {
	d.authOperator, d.authViewer = operatorToken, viewerToken
	return d
}

// authorize 校验 Bearer 令牌并返回角色;noAuth 表示未配置认证(放行)。
func (d *Dashboard) authorize(r *http.Request, requireOperator bool) (role string, code int, msg string) {
	if d.authOperator == "" && d.authViewer == "" {
		return "", 0, ""
	}
	h := r.Header.Get("Authorization")
	switch {
	case d.authOperator != "" && h == "Bearer "+d.authOperator:
		role = "operator"
	case d.authViewer != "" && h == "Bearer "+d.authViewer:
		role = "viewer"
	default:
		return "", http.StatusUnauthorized, "unauthorized"
	}
	if requireOperator && role != "operator" {
		return role, http.StatusForbidden, "operator role required"
	}
	return role, 0, ""
}

// Register 注册全部 REST 路由。
func (d *Dashboard) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/health", d.guard(false, d.health))
	mux.HandleFunc("GET /api/incidents", d.guard(false, d.listIncidents))
	mux.HandleFunc("GET /api/incident/{id}", d.guard(false, d.getIncident))
	mux.HandleFunc("GET /api/jobs", d.guard(false, d.listJobs))
	mux.HandleFunc("GET /api/notifications", d.guard(false, d.listNotifications))
	mux.HandleFunc("GET /api/approvals", d.guard(false, d.listApprovals))
	mux.HandleFunc("GET /api/export", d.guard(false, d.exportIncidents))
	mux.HandleFunc("POST /api/approve", d.guard(true, d.approve))
}

// guard 为 stdlib 路由套上分级鉴权(D03),与 Gin 传输同一策略。
func (d *Dashboard) guard(requireOperator bool, fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, code, msg := d.authorize(r, requireOperator); code != 0 {
			writeErr(w, code, msg)
			return
		}
		fn(w, r)
	}
}

// Index 输出内嵌单页仪表盘。
func (d *Dashboard) Index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, dashboardHTML)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	writeJSON(w, map[string]string{"error": msg})
}

func limitParam(r *http.Request, def, max int) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

func (d *Dashboard) listIncidents(w http.ResponseWriter, r *http.Request) {
	counts, err := d.svc.IncidentCounts()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	recent, err := d.svc.IncidentListFiltered(limitParam(r, 50, 500),
		r.URL.Query().Get("status"), r.URL.Query().Get("severity"), r.URL.Query().Get("rule_id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"counts": counts, "incidents": recent})
}

// getIncident 事件详情:事件 + 最新报告 + 审批。
func (d *Dashboard) getIncident(w http.ResponseWriter, r *http.Request) {
	detail, err := d.svc.Incident(r.PathValue("id"))
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, detail)
}

func (d *Dashboard) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := d.svc.JobList(limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"jobs": PublicJobs(jobs)})
}

func (d *Dashboard) listNotifications(w http.ResponseWriter, r *http.Request) {
	notices, err := d.svc.NotificationList(limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"notifications": PublicNotifications(notices)})
}

func (d *Dashboard) listApprovals(w http.ResponseWriter, r *http.Request) {
	approvals, err := d.svc.ApprovalList(r.URL.Query().Get("incident_id"), limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"approvals": PublicApprovals(approvals)})
}

// exportIncidents 导出脱敏事件视图(C08):只输出 DTO 字段(不含宿主路径/凭据),
// 浏览器下载为 JSON。报告正文仍走 /api/incident/{id} 的受控读取。
func (d *Dashboard) exportIncidents(w http.ResponseWriter, r *http.Request) {
	list, err := d.svc.IncidentListFiltered(limitParam(r, 100, 1000),
		r.URL.Query().Get("status"), r.URL.Query().Get("severity"), r.URL.Query().Get("rule_id"))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="akira-incidents.json"`)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{"incidents": list})
}

// health 健康探测(B07 迭代):alive 与 db_ready 分离,不做写操作。
func (d *Dashboard) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, d.svc.ProbeHealth())
}

// approve POST /api/approve {"incident_id","action_index","approver","note"}
// 校验:事件存在、动作存在于最新报告、未重复审批;仅记账,不执行修复。
func (d *Dashboard) approve(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		IncidentID  string `json:"incident_id"`
		ActionIndex int64  `json:"action_index"`
		Approver    string `json:"approver"`
		Note        string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON body: "+err.Error())
		return
	}
	action, err := d.svc.Approve(req.IncidentID, req.ActionIndex, req.Approver, req.Note)
	if err != nil {
		code := 500
		msg := err.Error()
		switch {
		case strings.Contains(msg, "required") || strings.Contains(msg, "out of range"):
			code = 400
		case strings.Contains(msg, "already approved") || strings.Contains(msg, "no report"):
			code = 409
		}
		writeErr(w, code, msg)
		return
	}
	// D03:写操作审计留痕(谁、对哪个事件、批准了哪个动作)
	slog.Info("audit", "action", "approve", "incident_id", req.IncidentID,
		"action_index", req.ActionIndex, "approver", req.Approver)
	writeJSON(w, map[string]any{"status": "granted", "incident_id": req.IncidentID,
		"action_index": req.ActionIndex, "action": action})
}

// DashboardHTML 导出内嵌单页(供 Gin 传输层的 "/" 路由使用)。
func DashboardHTML() string { return dashboardHTML }

const dashboardHTML = `<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><title>Akira 平台仪表盘</title>
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
body{font-family:Consolas,'Microsoft YaHei',monospace;background:#141821;color:#d8dee9;margin:0;padding:16px}
h1{font-size:18px;margin:0 0 12px}
.counts span{display:inline-block;background:#1f2633;border-radius:4px;padding:4px 10px;margin-right:8px;font-size:13px}
table{border-collapse:collapse;width:100%;font-size:13px;margin-top:12px}
th,td{border-bottom:1px solid #2a3140;padding:5px 8px;text-align:left;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:420px}
th{color:#8892a6;font-weight:normal}
tr:hover td{background:#1b2230}
td a{color:#7fb2ff;text-decoration:none}
.badge{border-radius:3px;padding:1px 6px;font-size:12px}
.succeeded{background:#1d3a2a;color:#7ee787}.failed{background:#3a1d24;color:#ff7b72}
.needs_review{background:#3a3220;color:#e3b341}.queued,.running{background:#1e2c46;color:#79c0ff}
#canceled{background:#2a2a2a;color:#aaa}
#detail{margin-top:14px;background:#1a1f2b;border:1px solid #2a3140;border-radius:6px;padding:12px;font-size:13px;display:none}
pre{white-space:pre-wrap;color:#a5d6ff;font-size:12px}
button{background:#2d5cd6;border:0;color:#fff;padding:4px 10px;border-radius:4px;cursor:pointer;font-size:12px}
.small{color:#8892a6;font-size:12px}
</style></head><body>
<h1>Akira 平台 <span class="small" id="ts"></span></h1>
<div class="small">访问令牌(仅当前页面内存,不写入存储)：<input type="password" id="auth-token" autocomplete="off" placeholder="可选,仅鉴权时需要"> <button id="clear-token">清除</button> <span id="auth-state"></span></div>
<div class="counts" id="counts"></div>
<div class="small">筛选(C08)：
<select id="f-status"><option value="">状态:全部</option><option>succeeded</option><option>needs_review</option><option>failed</option><option>queued</option><option>running</option><option>canceled</option></select>
<select id="f-severity"><option value="">级别:全部</option><option>P0</option><option>P1</option><option>P2</option><option>P3</option></select>
<input type="text" id="f-rule" placeholder="规则 ID(可空)" autocomplete="off">
<button id="f-clear">重置</button></div>
<table id="tbl"><thead><tr><th>状态</th><th>事件</th><th>规则</th><th>级别</th><th>次数</th><th>最后 seen</th><th>标题</th></tr></thead><tbody></tbody></table>
<div id="detail"></div>
<script>
let sel=null;
let authToken='';
const tokenInput=document.getElementById('auth-token');
tokenInput.addEventListener('input',()=>{authToken=tokenInput.value;document.getElementById('auth-state').textContent=authToken?'已设置':'未设置';refresh();});
document.getElementById('clear-token').addEventListener('click',()=>{authToken='';tokenInput.value='';document.getElementById('auth-state').textContent='已清除';refresh();});
function el(tag,text,cls){const e=document.createElement(tag);if(text!==undefined)e.appendChild(document.createTextNode(String(text)));if(cls)e.className=cls;return e;}
async function apiFetch(url,opts){
 const headers=Object.assign({},(opts&&opts.headers)||{});
 if(authToken)headers['Authorization']='Bearer '+authToken;
 const r=await fetch(url,Object.assign({},opts,{headers}));
 if(r.status===401){document.getElementById('auth-state').textContent='401 未授权：请填写访问令牌';throw new Error('401');}
 return r.json();
}
async function refresh(){
 const fstatus=document.getElementById('f-status').value;
 const fsev=document.getElementById('f-severity').value;
 const frule=document.getElementById('f-rule').value.trim();
 const q=new URLSearchParams();
 if(fstatus)q.set('status',fstatus);
 if(fsev)q.set('severity',fsev);
 if(frule)q.set('rule_id',frule);
 let d;try{d=await apiFetch('/api/incidents?'+q.toString());}catch(e){return;}
 const counts=document.getElementById('counts');counts.textContent='';
 Object.entries(d.counts||{}).forEach(([k,v])=>{const s=el('span');s.appendChild(el('b',k+': '));s.appendChild(document.createTextNode(String(v)));counts.appendChild(s);});
 document.getElementById('ts').textContent=new Date().toLocaleTimeString();
 const tb=document.querySelector('#tbl tbody');tb.textContent='';
 (d.incidents||[]).forEach(i=>{
  const tr=document.createElement('tr');
  const td0=el('td');td0.appendChild(el('span',i.status,'badge '+i.status));tr.appendChild(td0);
  const td1=el('td');const a=el('a',i.id);a.href='#';a.addEventListener('click',ev=>{ev.preventDefault();show(i.id);});td1.appendChild(a);tr.appendChild(td1);
  [i.rule_id,i.severity,i.count,new Date(i.last_seen_ms).toLocaleTimeString(),i.title].forEach(v=>tr.appendChild(el('td',v)));
  tb.appendChild(tr);
 });
}
async function show(id){
 let d;try{d=await apiFetch('/api/incident/'+encodeURIComponent(id));}catch(e){return;}
 const box=document.getElementById('detail');box.style.display='block';box.textContent='';sel=id;
 const rep=d.report||{};const approvals=d.approvals||[];const inc=d.incident||{};
 const head=el('b',id);head.appendChild(document.createTextNode(' ('+(inc.status||'')+') '));
 head.appendChild(el('span','rule='+(inc.rule_id||'')+' source='+(inc.source_id||''),'small'));
 box.appendChild(head);
 box.appendChild(el('p',rep.summary||'暂无报告'));
 box.appendChild(el('p','根因: '+(rep.root_cause||'-'),'small'));
 const evs=(rep.evidence||[]).map(x=>typeof x==='string'?x:(x.id+':'+x.start_line+'-'+x.end_line)).join(' | ')||'-';
 box.appendChild(el('p','证据: '+evs,'small'));
 const ol=el('ol');
 (rep.actions||[]).forEach((a,idx)=>{
  const li=document.createElement('li');li.appendChild(document.createTextNode(a+' '));
  const ok=approvals.some(x=>x.action_index===idx&&x.status==='granted');
  if(ok){li.appendChild(el('span','已审批','badge succeeded'));}
  else{const b=el('button','审批');b.addEventListener('click',()=>approve(idx));li.appendChild(b);}
  ol.appendChild(li);
 });
 box.appendChild(ol);
 box.appendChild(el('p','审批记录: '+(approvals.map(x=>x.approver+'#'+x.action_index).join(', ')||'无'),'small'));
 box.appendChild(el('p','审批仅记录授权,不自动执行修复动作。','small'));
}
async function approve(idx){
 if(!confirm('确认审批动作 #'+idx+'?'))return;
 let d;try{d=await apiFetch('/api/approve',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({incident_id:sel,action_index:idx,approver:prompt('审批人?')||'',note:''})});}catch(e){return;}
 if(d.error)alert('失败: '+d.error);
 show(sel);
}
refresh();setInterval(refresh,5000);
['f-status','f-severity'].forEach(id=>document.getElementById(id).addEventListener('change',refresh));
document.getElementById('f-rule').addEventListener('input',refresh);
document.getElementById('f-clear').addEventListener('click',()=>{document.getElementById('f-status').value='';document.getElementById('f-severity').value='';document.getElementById('f-rule').value='';refresh();});
</script></body></html>`
