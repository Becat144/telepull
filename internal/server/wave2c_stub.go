package server

import "net/http"

// registerWave2C 挂载 Wave 2C（资产索引、哈希/画面去重、高清推荐、重复管理、
// 编码复核决策、在线预览、详情、封面墙、九宫格、转码与字幕配对）路由。
func (s *Server) registerWave2C(private, queue *http.ServeMux) {
	queue.HandleFunc("GET /api/dedup/policy", s.w2cDedupPolicy)
	queue.HandleFunc("PUT /api/dedup/policy", s.w2cDedupPolicy)
	queue.HandleFunc("POST /api/tasks/{id}/codec-decision", s.w2cCodecDecision)

	queue.HandleFunc("POST /api/duplicates/similarity-scan", s.w2cSimilarityScan)
	queue.HandleFunc("GET /api/duplicates/quality-policy", s.w2cQualityPolicy)
	queue.HandleFunc("PUT /api/duplicates/quality-policy", s.w2cQualityPolicy)
	queue.HandleFunc("POST /api/duplicates/{id}/recommend", s.w2cRecommend)
	queue.HandleFunc("GET /api/duplicates/groups", s.w2cListDuplicateGroups)
	queue.HandleFunc("POST /api/duplicates/plans", s.w2cCreateDuplicatePlan)
	queue.HandleFunc("POST /api/duplicates/plans/{id}/commit", s.w2cCommitDuplicatePlan)

	queue.HandleFunc("GET /api/assets", s.w2cListAssets)
	queue.HandleFunc("GET /api/assets/{id}", s.w2cAssetDetail)
	queue.HandleFunc("PATCH /api/assets/{id}", s.w2cPatchAsset)
	queue.HandleFunc("GET /api/assets/{id}/stream", s.w2cAssetStream)
	queue.HandleFunc("HEAD /api/assets/{id}/stream", s.w2cAssetStream)
	queue.HandleFunc("POST /api/assets/{id}/probe", s.w2cAssetProbe)
	queue.HandleFunc("GET /api/assets/{id}/cover", s.w2cAssetCover)
	queue.HandleFunc("GET /api/assets/{id}/storyboard", s.w2cGetStoryboard)
	queue.HandleFunc("POST /api/assets/{id}/storyboard", s.w2cPostStoryboard)
	queue.HandleFunc("GET /api/assets/{id}/storyboard/image", s.w2cStoryboardImage)

	queue.HandleFunc("GET /api/transcode-policy", s.w2cTranscodePolicy)
	queue.HandleFunc("PUT /api/transcode-policy", s.w2cTranscodePolicy)
	queue.HandleFunc("POST /api/assets/{id}/transcodes", s.w2cPostTranscode)
	queue.HandleFunc("GET /api/transcodes", s.w2cListTranscodes)

	queue.HandleFunc("GET /api/assets/{id}/subtitle-candidates", s.w2cSubtitleCandidates)
	queue.HandleFunc("POST /api/assets/{id}/subtitles", s.w2cPairSubtitle)
	queue.HandleFunc("DELETE /api/assets/{id}/subtitles/{subId}", s.w2cUnpairSubtitle)
}
