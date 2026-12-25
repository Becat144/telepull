package proxy

import (
	"net/url"
	"strconv"
	"strings"
)

// ParseSubscriptionOptions 控制订阅解析策略。
type ParseSubscriptionOptions struct {
	SubscriptionID    string
	AllowPrivateHosts bool // 默认 false：自动订阅节点默认仅允许公网服务器
	BlockedPorts      []uint16
}

// ParseSubscription 解析 Base64 或纯文本节点列表订阅内容，并标记 SubscriptionID。
func ParseSubscription(data []byte, opts ParseSubscriptionOptions) (ImportResult, error) {
	nodeOpts := NodeValidationOptions{
		RequirePublicHost: !opts.AllowPrivateHosts,
		BlockedPorts:      opts.BlockedPorts,
	}
	res, err := parseImportWithOptions(data, ImportFormatAuto, MaxSubscriptionDecodedBytes, MaxSubscriptionNodes, nodeOpts)
	if err != nil {
		return ImportResult{}, err
	}
	if opts.SubscriptionID != "" {
		for i := range res.Nodes {
			res.Nodes[i].SubscriptionID = opts.SubscriptionID
		}
	}
	return res, nil
}

// MergeSubscriptionNodes 更新某个订阅的节点列表：
// - 保留其他订阅和手动导入的节点
// - 若当前活动节点属于该订阅但已从新列表中移除，保留其加密快照并标记 RemovedFromSub=true，避免打断下载
// - 更新失败时调用方不得调用此函数，旧节点保持不变
func MergeSubscriptionNodes(existing []Node, subscriptionID string, incoming []Node, activeNodeID string) ([]Node, bool) {
	merged := make([]Node, 0, len(existing)+len(incoming))
	activeRemoved := false

	incomingByFP := make(map[string]bool, len(incoming))
	for _, n := range incoming {
		incomingByFP[nodeFingerprint(n)] = true
	}

	var activeSnapshot *Node
	for _, n := range existing {
		if n.SubscriptionID != subscriptionID {
			merged = append(merged, n)
			continue
		}
		if n.ID == activeNodeID {
			// 如果新列表不包含与活动节点相同指纹的节点，则保留快照。
			if !incomingByFP[nodeFingerprint(n)] {
				snap := n
				snap.RemovedFromSub = true
				activeSnapshot = &snap
				activeRemoved = true
			}
		}
	}

	// 避免超过总节点上限
	remaining := MaxTotalNodes - len(merged)
	if activeSnapshot != nil {
		remaining--
	}
	if remaining < 0 {
		remaining = 0
	}
	if len(incoming) > remaining {
		incoming = incoming[:remaining]
	}

	// 若新列表中包含同指纹节点且之前就是活动节点，保留原 ID 以避免 active_node_id 失效。
	var activeFP string
	for _, n := range existing {
		if n.ID == activeNodeID && n.SubscriptionID == subscriptionID {
			activeFP = nodeFingerprint(n)
			break
		}
	}
	for _, n := range incoming {
		n.SubscriptionID = subscriptionID
		n.RemovedFromSub = false
		if activeFP != "" && nodeFingerprint(n) == activeFP {
			n.ID = activeNodeID
			activeFP = ""
		}
		merged = append(merged, n)
	}
	if activeSnapshot != nil {
		merged = append(merged, *activeSnapshot)
	}
	return merged, activeRemoved
}

// ParseSubscriptionUserInfo 解析标准 Subscription-Userinfo 响应头（如 upload=1; download=2; total=3; expire=4）。
// 若响应头为空或不包含任何有效数值字段，则返回 nil。
func ParseSubscriptionUserInfo(header string) *SubscriptionUserInfo {
	header = strings.TrimSpace(header)
	if header == "" {
		return nil
	}
	var info SubscriptionUserInfo
	parsed := false
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		valStr := strings.TrimSpace(kv[1])
		if valStr == "" {
			continue
		}
		val, err := strconv.ParseInt(valStr, 10, 64)
		if err != nil {
			fval, ferr := strconv.ParseFloat(valStr, 64)
			if ferr != nil || fval < 0 {
				continue
			}
			val = int64(fval)
		}
		if val < 0 {
			continue
		}
		switch key {
		case "upload":
			info.Upload = val
			parsed = true
		case "download":
			info.Download = val
			parsed = true
		case "total":
			info.Total = val
			parsed = true
		case "expire":
			info.Expire = val
			parsed = true
		}
	}
	if !parsed {
		return nil
	}
	return &info
}

// SubscriptionSummaryFrom 生成不含完整 URL 的脱敏订阅摘要。
func (s Subscription) Summary() SubscriptionSummary {
	host := ""
	if u, err := url.Parse(s.URL); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	var userInfo *SubscriptionUserInfo
	if s.UserInfo != nil {
		cp := *s.UserInfo
		userInfo = &cp
	}
	return SubscriptionSummary{
		ID:                 s.ID,
		Name:               s.Name,
		Host:               host,
		Enabled:            s.Enabled,
		FetchMode:          s.FetchMode,
		UpdateIntervalHour: s.UpdateIntervalHour,
		LastAttemptAt:      s.LastAttemptAt,
		LastSuccessAt:      s.LastSuccessAt,
		LastErrorCode:      s.LastErrorCode,
		UserInfo:           userInfo,
	}
}
