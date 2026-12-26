package server

import "net/http"

// registerWave2B 挂载 Wave 2B-1 的发现、目录、选择计划、话题与发送人、跳过与广告策略路由。
// #13、#16、#17 HTTP、#18、#19、#20、#29 由 Wave 2B-2 在 wave2b2_stub.go 注册。
func (s *Server) registerWave2B(private, queue *http.ServeMux) {
	queue.HandleFunc("POST /api/sources/parse-topic", s.parseTopicLink)
	queue.HandleFunc("GET /api/sources/{id}/senders", s.listSourceSenders)
	queue.HandleFunc("GET /api/sources/{id}/ad-policy", s.getSourceAdPolicy)
	queue.HandleFunc("PUT /api/sources/{id}/ad-policy", s.putSourceAdPolicy)
	queue.HandleFunc("POST /api/ad-policy/preview", s.previewAdPolicy)
	queue.HandleFunc("POST /api/catalog/sync", s.syncCatalog)
	queue.HandleFunc("GET /api/catalog/items", s.listCatalogItems)
	queue.HandleFunc("GET /api/catalog/items/{id}/cover", s.catalogThumbnail)
	private.HandleFunc("GET /api/catalog/items/{id}/stream", s.catalogVideoStream)
	queue.HandleFunc("GET /api/catalog/search", s.searchCatalog)
	queue.HandleFunc("DELETE /api/catalog/cache", s.clearCatalogCache)
	queue.HandleFunc("GET /api/skips", s.listSkips)
	queue.HandleFunc("DELETE /api/skips", s.clearSkips)
	queue.HandleFunc("POST /api/skips/{id}/retry", s.retrySkip)
	queue.HandleFunc("POST /api/selection-plans", s.createSelectionPlan)
	queue.HandleFunc("GET /api/selection-plans/{id}", s.getSelectionPlan)
	queue.HandleFunc("GET /api/selection-plans/{id}/items", s.listSelectionPlanItems)
	queue.HandleFunc("POST /api/selection-plans/{id}/select", s.selectSelectionPlan)
	queue.HandleFunc("POST /api/selection-plans/{id}/commit", s.commitSelectionPlan)
	_ = private
	s.wireSavedCommandHook()
}
