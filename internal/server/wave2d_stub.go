package server

import "net/http"

// registerWave2D 挂载 Wave 2D（存储池、回收清理、外部导入、S3/WebDAV、代理自愈、巡检补档与健康指标）路由。
func (s *Server) registerWave2D(private, queue *http.ServeMux) {
	private.HandleFunc("GET /api/storage/pools", s.getStoragePools)
	private.HandleFunc("PUT /api/storage/pools", s.putStoragePools)
	private.HandleFunc("POST /api/storage/pools/preview", s.previewStoragePool)

	private.HandleFunc("GET /api/retention/policy", s.getRetentionPolicy)
	private.HandleFunc("PUT /api/retention/policy", s.putRetentionPolicy)
	private.HandleFunc("POST /api/retention/plans", s.createRetentionPlan)
	private.HandleFunc("POST /api/retention/plans/{id}/commit", s.commitRetentionPlan)
	private.HandleFunc("GET /api/trash", s.listTrashEntries)
	private.HandleFunc("POST /api/trash/{id}/restore", s.restoreTrashEntry)
	private.HandleFunc("POST /api/trash/purge", s.purgeTrashEntries)

	private.HandleFunc("POST /api/library/imports", s.createLibraryImport)
	private.HandleFunc("POST /api/library/imports/{id}/commit", s.commitLibraryImport)

	private.HandleFunc("POST /api/drive/probe", s.probeDriveStorage)
	private.HandleFunc("POST /api/drive/accounts", s.createDriveStorageAccount)

	private.HandleFunc("GET /api/proxy/failover", s.getProxyFailover)
	private.HandleFunc("PUT /api/proxy/failover", s.putProxyFailover)
	private.HandleFunc("GET /api/proxy/failover/events", s.listProxyFailoverEvents)
	private.HandleFunc("GET /api/proxy/ranking", s.getProxyRanking)
	private.HandleFunc("PUT /api/proxy/ranking", s.putProxyRanking)
	private.HandleFunc("POST /api/proxy/ranking/probe", s.probeProxyRanking)

	private.HandleFunc("POST /api/integrity/runs", s.runIntegrityCheck)
	private.HandleFunc("GET /api/integrity/results", s.listIntegrityResults)
	private.HandleFunc("GET /api/repair-policy", s.getRepairPolicy)
	private.HandleFunc("PUT /api/repair-policy", s.putRepairPolicy)
	private.HandleFunc("GET /api/repairs", s.listRepairRecords)
	private.HandleFunc("POST /api/repairs", s.createRepairRecords)

	private.HandleFunc("GET /api/health/metrics", s.getHealthMetrics)
	private.HandleFunc("PUT /api/health/thresholds", s.putHealthThresholds)

	private.HandleFunc("GET /api/recovery/status", s.getRecoveryStatus)
	private.HandleFunc("POST /api/recovery/check", s.checkRecoveryNow)

	s.wg.Add(3)
	go s.wave2dFailoverLoop()
	go s.wave2dRankingLoop()
	go s.wave2dRecoveryLoop()
	_ = queue
}
