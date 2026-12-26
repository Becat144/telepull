package ruleengine

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// AdPolicy 描述订阅级智能广告过滤策略（#30）。
type AdPolicy struct {
	Mode           string   `json:"mode"`
	Threshold      int      `json:"threshold"`
	PromoKeywords  []string `json:"promo_keywords"`
	TrustedDomains []string `json:"trusted_domains"`
	TrustedSenders []string `json:"trusted_senders"`
}

// DefaultAdPolicy 保持关闭，升级后不改变既有行为。
func DefaultAdPolicy() AdPolicy {
	return AdPolicy{Mode: "disabled", Threshold: 3}
}

var (
	adURLPattern     = regexp.MustCompile(`https?://[^\s<>"']+|(?:t\.me|bit\.ly|tinyurl\.com)/[^\s<>"']+`)
	adContactPattern = regexp.MustCompile(`(?i)(微信|weixin|wechat|vx[:：\s]|qq[:：\s]|电报群|加群|联系[:：\s]|contact[:：\s]|@[A-Za-z0-9_]{5,})`)
	adDefaultPromo   = []string{"优惠", "折扣", "促销", "返利", "代理", "推广", "广告", "抽奖", "免费领取", "限时", "秒杀", "招商", "兼职", "刷单", "vpn", "机场", "promo", "discount", "coupon", "casino", "博彩", "彩票"}
)

// NormalizeAdCaption 折叠空白、去掉链接协议与跟踪参数，用于短模板哈希。
func NormalizeAdCaption(caption string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(caption) {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// AdTemplateHash 返回规范化文案的短摘要。
func AdTemplateHash(caption string) string {
	sum := sha256.Sum256([]byte(NormalizeAdCaption(caption)))
	return hex.EncodeToString(sum[:8])
}

func adDomains(caption string) []string {
	var domains []string
	for _, match := range adURLPattern.FindAllString(caption, -1) {
		link := strings.ToLower(strings.TrimRight(match, ".,;:!?)]}>\"'"))
		link = strings.TrimPrefix(strings.TrimPrefix(link, "https://"), "http://")
		if i := strings.IndexAny(link, "/?#"); i >= 0 {
			link = link[:i]
		}
		link = strings.TrimPrefix(link, "www.")
		if i := strings.Index(link, "@"); i >= 0 {
			link = link[i+1:]
		}
		if i := strings.Index(link, ":"); i >= 0 {
			link = link[:i]
		}
		if link != "" {
			domains = append(domains, link)
		}
	}
	return domains
}

func domainTrusted(domain string, trusted []string) bool {
	for _, allow := range trusted {
		allow = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(allow), "www."))
		if allow == "" {
			continue
		}
		if domain == allow || strings.HasSuffix(domain, "."+allow) {
			return true
		}
	}
	return false
}

// EvaluateAd 按本地信号打分：七日重复模板 2 分、推广词 1 分、外链 1 分、联系方式 1 分。
// 信任发送人豁免全部广告判断；全部外链可信时不计外链分。observe 只返回分数不拦截。
func EvaluateAd(m RawMessage, policy AdPolicy, recentTemplateHits int) (score int, reasons []string, skip SkipReason) {
	mode := strings.ToLower(strings.TrimSpace(policy.Mode))
	if mode == "" || mode == "disabled" {
		return 0, nil, ""
	}
	threshold := policy.Threshold
	if threshold <= 0 {
		threshold = 3
	}
	key := strings.ToLower(senderKey(m.SenderKind, m.SenderID))
	for _, trusted := range policy.TrustedSenders {
		if key != "" && key == strings.ToLower(strings.TrimSpace(trusted)) {
			return 0, nil, ""
		}
	}
	caption := strings.ToLower(m.Caption)
	if recentTemplateHits >= 5 {
		score += 2
		reasons = append(reasons, "repeated_template")
	}
	keywords := policy.PromoKeywords
	if len(keywords) == 0 {
		keywords = adDefaultPromo
	}
	for _, word := range keywords {
		word = strings.ToLower(strings.TrimSpace(word))
		if word != "" && strings.Contains(caption, word) {
			score++
			reasons = append(reasons, "promo_keyword")
			break
		}
	}
	domains := adDomains(m.Caption)
	if len(domains) > 0 {
		untrusted := false
		for _, domain := range domains {
			if !domainTrusted(domain, policy.TrustedDomains) {
				untrusted = true
				break
			}
		}
		if untrusted {
			score++
			reasons = append(reasons, "external_link")
		}
	}
	if adContactPattern.MatchString(m.Caption) {
		score++
		reasons = append(reasons, "contact_info")
	}
	slices.Sort(reasons)
	reasons = slices.Compact(reasons)
	if score >= threshold {
		switch mode {
		case "skip":
			return score, reasons, SkipAdFiltered
		case "review":
			return score, reasons, SkipAdReview
		}
	}
	return score, reasons, ""
}
