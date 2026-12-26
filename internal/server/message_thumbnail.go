package server

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// 只读已保存的 Telegram 消息，不为列表滚动触发远程下载。
type messageThumb struct {
	Type  string
	Bytes []byte
}
type thumbnailMedia struct {
	Document   struct{ Thumbs []messageThumb }
	VideoCover struct{ Sizes []messageThumb }
}

func messageThumbnail(raw string) []byte {
	var msg struct {
		Raw   struct{ Media thumbnailMedia }
		Media thumbnailMedia
	}
	if len(raw) == 0 || len(raw) > 4<<20 || json.Unmarshal([]byte(raw), &msg) != nil {
		return nil
	}
	var stripped []byte
	for _, thumbs := range [][]messageThumb{msg.Raw.Media.Document.Thumbs, msg.Raw.Media.VideoCover.Sizes, msg.Media.Document.Thumbs, msg.Media.VideoCover.Sizes} {
		for _, thumb := range thumbs {
			b := thumb.Bytes
			if len(b) == 0 || len(b) > 512<<10 {
				continue
			}
			if thumb.Type == "i" {
				if stripped == nil {
					stripped = inflatePreview(b)
				}
				continue
			}
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err == nil && cfg.Width <= 2048 && cfg.Height <= 2048 {
				if _, err = jpeg.Decode(bytes.NewReader(b)); err == nil {
					return b
				}
			}
		}
	}
	return stripped
}

// Telegram 精简预览只保留版本、高宽及扫描数据，用相同量化参数生成标准 JPEG 头。
func inflatePreview(data []byte) []byte {
	if len(data) < 4 || len(data) > 16<<10 || data[0] != 1 || data[1] == 0 || data[2] == 0 {
		return nil
	}
	img := image.NewYCbCr(image.Rect(0, 0, int(data[2]), int(data[1])), image.YCbCrSubsampleRatio420)
	var buf bytes.Buffer
	if jpeg.Encode(&buf, img, &jpeg.Options{Quality: 20}) != nil {
		return nil
	}
	header := buf.Bytes()
	sos := bytes.Index(header, []byte{0xff, 0xda})
	if sos < 0 || sos+4 > len(header) {
		return nil
	}
	end := sos + 2 + int(header[sos+2])*256 + int(header[sos+3])
	if end > len(header) {
		return nil
	}
	out := append(header[:end], data[3:]...)
	out = append(out, 0xff, 0xd9)
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		return nil
	}
	return out
}

func serveMessageThumbnail(w http.ResponseWriter, raw string) {
	img := messageThumbnail(raw)
	if len(img) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(img)
}

func (s *Server) assetMessageThumbnail(w http.ResponseWriter, a store.Asset) {
	if a.PeerKey != "" && a.MsgID > 0 {
		if task, err := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID); err == nil {
			serveMessageThumbnail(w, task.TDLMsgJSON)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) catalogThumbnail(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	rows, err := s.db.CatalogItemsByIDs(s.wave2bAccountID(), []int64{id})
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if len(rows) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	serveMessageThumbnail(w, rows[0].RawJSON)
}
