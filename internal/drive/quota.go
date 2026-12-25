package drive

import (
	"context"
	"errors"
	"net/http"
)

// GoogleQuota 返回 Google 账号跨服务的已用量及总配额。未设置上限时 Limit 为空。
type GoogleQuota struct {
	Usage uint64
	Limit *uint64
}

func (s Service) GoogleQuota(ctx context.Context, acc Account) (GoogleQuota, error) {
	if acc.Provider != ProviderGoogle {
		return GoogleQuota{}, errors.New("需要 Google Drive 账号")
	}
	c, err := s.connect(ctx, acc)
	if err != nil {
		return GoogleQuota{}, err
	}
	defer c.close()
	var about struct {
		StorageQuota struct {
			Usage *uint64 `json:"usage,string"`
			Limit *uint64 `json:"limit,string"`
		}
	}
	const endpoint = "https://www.googleapis.com/drive/v3/about?fields=storageQuota(limit,usage)"
	if _, _, err := c.request(ctx, http.MethodGet, endpoint, nil, "", &about); err != nil {
		return GoogleQuota{}, err
	}
	q := about.StorageQuota
	if q.Usage == nil {
		return GoogleQuota{}, errors.New("Google 未返回已用空间")
	}
	return GoogleQuota{Usage: *q.Usage, Limit: q.Limit}, nil
}
