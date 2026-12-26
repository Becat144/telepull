package server

import "net/http"

// registerWave2A 挂载 Wave 2A-1（分时段调度、限速、排序、预估、分组、额度、完成后动作与智能并发）。
func (s *Server) registerWave2A(private, queue *http.ServeMux) {
	if s.ctx != nil {
		s.ensureWave2A()
	}
	// #01 分时段下载
	queue.HandleFunc("GET /api/schedule", s.getSchedule)
	queue.HandleFunc("PUT /api/schedule", s.putSchedule)
	queue.HandleFunc("GET /api/schedule/effective", s.getScheduleEffective)
	// #02 下载速度限制：实例总限速仅主账号可写，子账号只读。
	private.HandleFunc("GET /api/profiles/bandwidth", s.getProfilesBandwidth)
	if !s.child {
		private.HandleFunc("PUT /api/profiles/bandwidth", s.putProfilesBandwidth)
	}
	queue.HandleFunc("GET /api/bandwidth", s.getBandwidth)
	queue.HandleFunc("PUT /api/bandwidth", s.putBandwidth)
	// #03 拖拽排序 & #04 智能排序
	queue.HandleFunc("POST /api/queue/reorder", s.reorderQueue)
	queue.HandleFunc("GET /api/queue/order", s.getQueueOrder)
	queue.HandleFunc("PUT /api/queue/order", s.putQueueOrder)
	// #05 剩余时间预估
	queue.HandleFunc("GET /api/queue/estimate", s.getQueueEstimate)
	// #06 任务分组
	queue.HandleFunc("GET /api/queue/groups", s.getQueueGroups)
	queue.HandleFunc("POST /api/queue/groups/action", s.groupAction)
	// #08 每日下载额度
	queue.HandleFunc("GET /api/quota", s.getQuota)
	queue.HandleFunc("PUT /api/quota", s.putQuota)
	queue.HandleFunc("GET /api/quota/usage", s.getQuotaUsage)
	// #10 下载完成后动作
	queue.HandleFunc("GET /api/completion-actions", s.listCompletionActions)
	queue.HandleFunc("POST /api/completion-actions", s.createCompletionAction)
	queue.HandleFunc("DELETE /api/completion-actions/{id}", s.deleteCompletionAction)
	queue.HandleFunc("POST /api/claiming/resume", s.resumeClaiming)
	// #43 智能并发调节
	queue.HandleFunc("GET /api/adaptive-concurrency", s.getAdaptiveConcurrency)
	queue.HandleFunc("PUT /api/adaptive-concurrency", s.putAdaptiveConcurrency)
}
