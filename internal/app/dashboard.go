package app

// 平台 HTTP 仪表盘(阶段7):内嵌单页 + 只读 REST + 审批提交。
// 地址由 config server.addr 提供,生产建议仅绑定 127.0.0.1;
// 只读接口不暴露任何执行能力,审批只记账不触发修复动作。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/storage"
)

// Dashboard 是平台仪表盘的 HTTP 层。
type Dashboard struct {
	store *storage.SQLiteStore
}

func NewDashboard(store *storage.SQLiteStore) *Dashboard {
	return &Dashboard{store: store}
}

// Register 注册全部 REST 路由。
func (d *Dashboard) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/incidents", d.listIncidents)
	mux.HandleFunc("GET /api/incident/{id}", d.getIncident)
	mux.HandleFunc("GET /api/jobs", d.listJobs)
	mux.HandleFunc("GET /api/notifications", d.listNotifications)
	mux.HandleFunc("GET /api/approvals", d.listApprovals)
	mux.HandleFunc("POST /api/approve", d.approve)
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
	recent, err := d.store.RecentIncidents(limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	counts, err := d.store.CountIncidentsByStatus()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"counts": counts, "incidents": recent})
}

// getIncident 事件详情:事件 + 最新报告 + 审批。
func (d *Dashboard) getIncident(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	inc, err := d.store.GetIncident(id)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	payload, err := d.store.LatestReportByIncident(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	approvals, err := d.store.ListApprovals(id, 50)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"incident": inc, "report": json.RawMessage(orNull(payload)), "approvals": approvals})
}

func (d *Dashboard) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := d.store.RecentJobs(limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"jobs": jobs})
}

func (d *Dashboard) listNotifications(w http.ResponseWriter, r *http.Request) {
	notices, err := d.store.RecentNotifications(limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"notifications": notices})
}

func (d *Dashboard) listApprovals(w http.ResponseWriter, r *http.Request) {
	approvals, err := d.store.ListApprovals(r.URL.Query().Get("incident_id"), limitParam(r, 50, 500))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"approvals": approvals})
}

// approve POST /api/approve {"incident_id","action_index","approver","note"}
// 校验:事件存在、动作存在于最新报告、未重复审批;仅记账,不执行修复。
func (d *Dashboard) approve(w http.ResponseWriter, r *http.Request) {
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
	if req.IncidentID == "" || req.Approver == "" || req.ActionIndex < 0 {
		writeErr(w, 400, "incident_id/action_index/approver required")
		return
	}
	inc, err := d.store.GetIncident(req.IncidentID)
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	payload, err := d.store.LatestReportByIncident(inc.ID)
	if err != nil || payload == "" {
		writeErr(w, 409, "incident has no report to approve")
		return
	}
	var rep diagnosis.Report
	if err := json.Unmarshal([]byte(payload), &rep); err != nil {
		writeErr(w, 500, "report payload corrupted: "+err.Error())
		return
	}
	if req.ActionIndex >= int64(len(rep.Actions)) {
		writeErr(w, 400, fmt.Sprintf("action_index %d out of range (report has %d actions)", req.ActionIndex, len(rep.Actions)))
		return
	}
	actionText := rep.Actions[req.ActionIndex]
	granted, err := d.store.HasApproval(inc.ID, req.ActionIndex)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if granted {
		writeErr(w, 409, "action already approved")
		return
	}
	if err := d.store.GrantApproval(inc.ID, req.ActionIndex, actionText, req.Approver, req.Note); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, map[string]any{"status": "granted", "incident_id": inc.ID,
		"action_index": req.ActionIndex, "action": actionText})
}

func orNull(s string) string {
	if strings.TrimSpace(s) == "" {
		return "null"
	}
	return s
}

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
<div class="counts" id="counts"></div>
<table id="tbl"><thead><tr><th>状态</th><th>事件</th><th>规则</th><th>级别</th><th>次数</th><th>最后 seen</th><th>标题</th></tr></thead><tbody></tbody></table>
<div id="detail"></div>
<script>
let sel=null;
async function refresh(){
 const d=await (await fetch('/api/incidents?limit=100')).json();
 const c=Object.entries(d.counts||{}).map(([k,v])=>'<span>'+k+': <b>'+v+'</b></span>').join('');
 document.getElementById('counts').innerHTML=c;
 document.getElementById('ts').textContent=new Date().toLocaleTimeString();
 const tb=document.querySelector('#tbl tbody');tb.innerHTML='';
 (d.incidents||[]).forEach(i=>{
  const tr=document.createElement('tr');
  tr.innerHTML='<td><span class="badge '+i.status+'">'+i.status+'</span></td>'+
   '<td><a href="#" onclick="show(\''+i.id+'\');return false">'+i.id+'</a></td>'+
   '<td>'+i.rule_id+'</td><td>'+i.severity+'</td><td>'+i.count+'</td>'+
   '<td>'+new Date(i.last_seen_ms).toLocaleTimeString()+'</td><td>'+i.title+'</td>';
  tb.appendChild(tr);
 });
}
async function show(id){
 const d=await (await fetch('/api/incident/'+encodeURIComponent(id))).json();
 const el=document.getElementById('detail');el.style.display='block';sel=id;
 const rep=d.report||{};
 const approvals=d.approvals||[];
 let acts=(rep.actions||[]).map((a,idx)=>{
  const ok=approvals.some(x=>x.action_index===idx&&x.status==='granted');
  return '<li>'+a+' '+(ok?'<span class="badge succeeded">已审批</span>':
   '<button onclick="approve('+idx+')">审批</button>')+'</li>';
 }).join('');
 el.innerHTML='<b>'+id+'</b> ('+d.incident.status+') <span class="small">rule='+
  d.incident.rule_id+' source='+d.incident.source_id+'</span>'+
  '<p>'+ (rep.summary||'暂无报告') +'</p><p class="small">根因: '+(rep.root_cause||'-')+'</p>'+
  '<p class="small">证据: '+((rep.evidence||[]).map(x=>typeof x==='string'?x:(x.id+':'+x.start_line+'-'+x.end_line)).join(' | ')||'-')+'</p>'+
  '<ol>'+acts+'</ol>'+
  '<p class="small">审批记录: '+approvals.map(x=>x.approver+'#'+x.action_index).join(', ')||'无'+'</p>'+
  '<p class="small">审批仅记录授权,不自动执行修复动作。</p>';
}
async function approve(idx){
 if(!confirm('确认审批动作 #'+idx+'?'))return;
 const r=await fetch('/api/approve',{method:'POST',headers:{'Content-Type':'application/json'},
  body:JSON.stringify({incident_id:sel,action_index:idx,approver:prompt('审批人?')||'',note:''})});
 const d=await r.json();if(d.error)alert('失败: '+d.error);
 show(sel);
}
refresh();setInterval(refresh,5000);
</script></body></html>`
