// Package server 提供 Wave 2B-2 的统一路由挂载。
package server

import "net/http"

// registerWave2B2 挂载评论视频、编辑追踪、指令配置、Bot 遥控、批量订阅、失效检测与规则模板路由。
func (s *Server) registerWave2B2(private, queue *http.ServeMux) {
	s.registerWave2B2Sources(queue)
	s.registerWave2B2Commands(private)
}
