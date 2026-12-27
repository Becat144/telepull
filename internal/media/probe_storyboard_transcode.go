package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

// Wave 2C 媒体原语：ffprobe 详情、画面指纹、九宫格拼图与离线转码。

// ErrNoFFprobe 表示未找到可信 ffprobe，调用方应降级展示基础信息。
var ErrNoFFprobe = errors.New("未找到可信的 ffprobe")

// ErrNoFFmpeg 表示未找到可信 ffmpeg。
var ErrNoFFmpeg = errors.New("未找到可信的 ffmpeg")

// maxProbeOutput 限制 ffprobe JSON 输出体积，防止异常文件撑爆内存。
const maxProbeOutput = 8 << 20

// DiscoverFFprobe 优先复用 ffmpeg 同目录的 ffprobe，再回退 PATH。
func DiscoverFFprobe(ffmpegCustom string) (string, error) {
	if ff, err := config.DiscoverFFmpeg(ffmpegCustom); err == nil {
		name := "ffprobe"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		candidate := filepath.Join(filepath.Dir(ff), name)
		if trustedProbe(candidate) == nil {
			return candidate, nil
		}
	}
	if p, err := exec.LookPath("ffprobe"); err == nil && trustedProbe(p) == nil {
		return p, nil
	}
	return "", ErrNoFFprobe
}

func trustedProbe(path string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("ffprobe 必须是常规文件")
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.Ext(real), ".exe") {
			return errors.New("ffprobe 必须为可执行文件")
		}
	} else if info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0002 != 0 {
		return errors.New("ffprobe 不可执行或全局可写")
	}
	if _, err := exec.LookPath(real); err != nil {
		return err
	}
	return nil
}

// ProbeStream 是白名单化的流信息，绝不透传任意 ffprobe 字段。
type ProbeStream struct {
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	CodecName   string `json:"codec_name"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	FPS         string `json:"fps,omitempty"`
	Channels    int    `json:"channels,omitempty"`
	SampleRate  string `json:"sample_rate,omitempty"`
	BitRate     int64  `json:"bit_rate,omitempty"`
	Language    string `json:"language,omitempty"`
	Title       string `json:"title,omitempty"`
	AttachedPic bool   `json:"-"`
}

// ProbeResult 汇总本地实测媒体信息。
type ProbeResult struct {
	Format          string        `json:"format"`
	VideoCodec      string        `json:"video_codec"`
	AudioCodecs     []string      `json:"audio_codecs"`
	SubtitleStreams []string      `json:"subtitle_streams"`
	Width           int           `json:"width"`
	Height          int           `json:"height"`
	FPS             string        `json:"fps"`
	DurationMS      int64         `json:"duration_ms"`
	BitRate         int64         `json:"bit_rate"`
	Streams         []ProbeStream `json:"streams"`
}

// AudioLanguages 返回音轨语言集合（去重、小写）。
func (p ProbeResult) AudioLanguages() []string {
	seen := map[string]bool{}
	var out []string
	for _, st := range p.Streams {
		if st.CodecType != "audio" || st.Language == "" {
			continue
		}
		lang := strings.ToLower(st.Language)
		if !seen[lang] {
			seen[lang] = true
			out = append(out, lang)
		}
	}
	return out
}

type cappedBuffer struct {
	buf bytes.Buffer
	cap int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.cap {
		return 0, errors.New("ffprobe 输出超过上限")
	}
	return c.buf.Write(p)
}

// Prober 封装受信 ffprobe 的调用。
type Prober struct {
	path string
	err  error
}

func NewProber(ffmpegCustom string) *Prober {
	p, e := DiscoverFFprobe(ffmpegCustom)
	return &Prober{p, e}
}

func (p *Prober) Available() bool { return p.err == nil }

// ProbeFile 以受限协议、超时与输出上限执行 ffprobe，跳过封面流。
func (p *Prober) ProbeFile(ctx context.Context, video string) (ProbeResult, error) {
	if p.err != nil {
		return ProbeResult{}, p.err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.path, "-v", "error",
		"-protocol_whitelist", "file,pipe",
		"-show_format", "-show_streams", "-of", "json", video)
	childproc.Configure(cmd)
	out := &cappedBuffer{cap: maxProbeOutput}
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return ProbeResult{}, fmt.Errorf("ffprobe 探测失败: %w (%s)", err, msg)
	}
	var raw struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
			BitRate    string `json:"bit_rate"`
		} `json:"format"`
		Streams []struct {
			Index        int    `json:"index"`
			CodecType    string `json:"codec_type"`
			CodecName    string `json:"codec_name"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			RFrameRate   string `json:"r_frame_rate"`
			AvgFrameRate string `json:"avg_frame_rate"`
			Channels     int    `json:"channels"`
			SampleRate   string `json:"sample_rate"`
			BitRate      string `json:"bit_rate"`
			Duration     string `json:"duration"`
			Tags         struct {
				Language string `json:"language"`
				Title    string `json:"title"`
			} `json:"tags"`
			Disposition struct {
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out.buf.Bytes(), &raw); err != nil {
		return ProbeResult{}, fmt.Errorf("ffprobe 输出解析失败: %w", err)
	}
	res := ProbeResult{Format: raw.Format.FormatName, AudioCodecs: []string{}, SubtitleStreams: []string{}, Streams: []ProbeStream{}}
	if sec, err := strconv.ParseFloat(raw.Format.Duration, 64); err == nil && sec > 0 {
		res.DurationMS = int64(sec * 1000)
	}
	res.BitRate, _ = strconv.ParseInt(raw.Format.BitRate, 10, 64)
	for _, st := range raw.Streams {
		if st.Disposition.AttachedPic == 1 {
			continue
		}
		stream := ProbeStream{
			Index: st.Index, CodecType: st.CodecType, CodecName: st.CodecName,
			Width: st.Width, Height: st.Height, Channels: st.Channels,
			SampleRate: st.SampleRate, Language: st.Tags.Language, Title: st.Tags.Title,
		}
		stream.BitRate, _ = strconv.ParseInt(st.BitRate, 10, 64)
		switch st.CodecType {
		case "video":
			stream.FPS = safeFPS(st.AvgFrameRate, st.RFrameRate)
			if res.VideoCodec == "" {
				res.VideoCodec = st.CodecName
				res.Width, res.Height = st.Width, st.Height
				res.FPS = stream.FPS
				if res.DurationMS == 0 {
					if sec, err := strconv.ParseFloat(st.Duration, 64); err == nil && sec > 0 {
						res.DurationMS = int64(sec * 1000)
					}
				}
			}
		case "audio":
			res.AudioCodecs = append(res.AudioCodecs, st.CodecName)
		case "subtitle":
			res.SubtitleStreams = append(res.SubtitleStreams, st.CodecName)
		}
		res.Streams = append(res.Streams, stream)
	}
	return res, nil
}

// safeFPS 按有理数计算帧率，分母为零或缺失返回空串。
func safeFPS(candidates ...string) string {
	for _, c := range candidates {
		num, den, ok := strings.Cut(strings.TrimSpace(c), "/")
		if !ok {
			continue
		}
		n, err1 := strconv.ParseFloat(num, 64)
		d, err2 := strconv.ParseFloat(den, 64)
		if err1 != nil || err2 != nil || d == 0 || n <= 0 || math.IsInf(n/d, 0) || math.IsNaN(n/d) {
			continue
		}
		return strconv.FormatFloat(n/d, 'f', 3, 64)
	}
	return ""
}

// FFmpegPath 暴露生成器持有的受信 ffmpeg 路径。
func (g *Generator) FFmpegPath() (string, error) {
	if g.discovery != nil {
		return "", g.discovery
	}
	return g.ffmpeg, nil
}

// Available 报告是否存在可用的受信 ffmpeg。
func (g *Generator) Available() bool { return g.discovery == nil }

// FrameHash 是单帧 dHash 指纹与质量评估。
type FrameHash struct {
	FrameNo int
	AtSec   float64
	Hash    uint64
	Quality int64
	Valid   bool
}

// HammingDistance 计算两个 64 位指纹的汉明距离。
func HammingDistance(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// Fingerprint 在 10%..90% 均匀取 9 帧，缩放为 9x8 灰度计算 dHash。
// 全黑或低信息帧标记为无效，不参与相似度比较。
func (g *Generator) Fingerprint(ctx context.Context, video string, durationSec float64) ([]FrameHash, error) {
	if g.discovery != nil {
		return nil, g.discovery
	}
	if durationSec <= 0 {
		return nil, errors.New("时长未知，无法抽取指纹")
	}
	out := make([]FrameHash, 0, 9)
	for i := 0; i < 9; i++ {
		at := durationSec * (0.1 + 0.1*float64(i))
		frame := FrameHash{FrameNo: i, AtSec: at}
		pixels, err := g.grayFrame(ctx, video, at, 9, 8)
		if err != nil {
			out = append(out, frame)
			continue
		}
		frame.Quality = frameVariance(pixels)
		frame.Valid = frame.Quality >= 16 && frameMean(pixels) >= 8
		if frame.Valid {
			frame.Hash = dHash9x8(pixels)
		}
		out = append(out, frame)
	}
	return out, nil
}

// grayFrame 抽取单帧并输出 w*h 的原始灰度像素。
func (g *Generator) grayFrame(ctx context.Context, video string, at float64, w, h int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.ffmpeg, "-nostdin", "-v", "error",
		"-ss", fmt.Sprintf("%.3f", at), "-i", video,
		"-frames:v", "1", "-vf", fmt.Sprintf("scale=%d:%d,format=gray", w, h),
		"-f", "rawvideo", "pipe:1")
	childproc.Configure(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := childproc.Run(cmd); err != nil {
		return nil, err
	}
	if buf.Len() != w*h {
		return nil, errors.New("灰度帧尺寸不符")
	}
	return buf.Bytes(), nil
}

func frameMean(px []byte) int64 {
	var sum int64
	for _, v := range px {
		sum += int64(v)
	}
	return sum / int64(len(px))
}

func frameVariance(px []byte) int64 {
	mean := frameMean(px)
	var acc int64
	for _, v := range px {
		d := int64(v) - mean
		acc += d * d
	}
	return acc / int64(len(px))
}

// dHash9x8 逐行比较相邻像素，得到 64 位差值哈希。
func dHash9x8(px []byte) uint64 {
	var hash uint64
	for row := 0; row < 8; row++ {
		for col := 0; col < 8; col++ {
			hash <<= 1
			if px[row*9+col] > px[row*9+col+1] {
				hash |= 1
			}
		}
	}
	return hash
}

// StoryboardFrame 记录九宫格中每格对应的采样时间。
type StoryboardFrame struct {
	Index        int     `json:"index"`
	TimestampSec float64 `json:"timestamp_sec"`
}

// Storyboard 取正片时长内 9 个等间隔中点帧，按比例缩放补边后拼为 3x3 JPEG。
// 短视频对时间点去重；部分失败只保留成功帧，全部失败才报错。
func (g *Generator) Storyboard(ctx context.Context, video, out string, durationSec float64, cellW, cellH int) ([]StoryboardFrame, error) {
	if g.discovery != nil {
		return nil, g.discovery
	}
	if durationSec <= 0 {
		return nil, errors.New("时长未知，无法生成多帧预览")
	}
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = 320, 180
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(out), ".tg-story-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	sheet := image.NewRGBA(image.Rect(0, 0, cellW*3, cellH*3))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{color.RGBA{16, 16, 16, 255}}, image.Point{}, draw.Src)
	frames := make([]StoryboardFrame, 0, 9)
	seen := map[int64]bool{}
	ok := 0
	for i := 0; i < 9; i++ {
		at := durationSec * (float64(i) + 0.5) / 9
		key := int64(at * 10)
		if seen[key] {
			continue
		}
		seen[key] = true
		framePath := filepath.Join(tmpDir, fmt.Sprintf("f%d.jpg", i))
		if err := g.frame(ctx, video, framePath, at); err != nil {
			continue
		}
		img, err := decodeJPEGFile(framePath)
		if err != nil {
			continue
		}
		cell := letterbox(img, cellW, cellH)
		x, y := (i%3)*cellW, (i/3)*cellH
		draw.Draw(sheet, image.Rect(x, y, x+cellW, y+cellH), cell, image.Point{}, draw.Src)
		frames = append(frames, StoryboardFrame{Index: i, TimestampSec: math.Round(at*100) / 100})
		ok++
	}
	if ok == 0 {
		return nil, errors.New("全部抽帧失败，无法生成多帧预览")
	}
	if err := atomic(out, func(f *os.File) error {
		return jpeg.Encode(f, sheet, &jpeg.Options{Quality: 82})
	}); err != nil {
		return nil, err
	}
	return frames, nil
}

func decodeJPEGFile(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	return img, err
}

// letterbox 按比例缩放并补黑边，绝不拉伸画面。
func letterbox(src image.Image, w, h int) image.Image {
	b := src.Bounds()
	scale := math.Min(float64(w)/float64(b.Dx()), float64(h)/float64(b.Dy()))
	sw, sh := max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.RGBA{0, 0, 0, 255}}, image.Point{}, draw.Src)
	ox, oy := (w-sw)/2, (h-sh)/2
	// 最近邻缩放足够生成缩略图，避免引入额外依赖。
	for y := 0; y < sh; y++ {
		sy := b.Min.Y + y*b.Dy()/sh
		for x := 0; x < sw; x++ {
			sx := b.Min.X + x*b.Dx()/sw
			dst.Set(ox+x, oy+y, src.At(sx, sy))
		}
	}
	return dst
}

// Cover 按目标宽度生成等比例封面，用于缩略图墙。
func (g *Generator) Cover(ctx context.Context, video, out string, at float64, width int) error {
	if g.discovery != nil {
		return g.discovery
	}
	if width <= 0 {
		width = 320
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return atomic(out, func(f *os.File) error {
		cmd := exec.CommandContext(ctx, g.ffmpeg, "-nostdin", "-v", "error",
			"-ss", fmt.Sprintf("%.3f", at), "-i", video,
			"-frames:v", "1", "-vf", fmt.Sprintf("scale=%d:-2", width),
			"-q:v", "3", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
		childproc.Configure(cmd)
		cmd.Stdout = f
		if err := childproc.Run(cmd); err != nil {
			return fmt.Errorf("封面截帧失败 %w", err)
		}
		if _, err := f.Seek(0, 0); err != nil {
			return err
		}
		_, err := jpeg.DecodeConfig(f)
		return err
	})
}

// TranscodePresets 是允许的转码预设。
var TranscodePresets = []string{"remux", "h264_compat", "hevc_save"}

// ValidTranscodePreset 校验预设名。
func ValidTranscodePreset(preset string) bool {
	switch preset {
	case "remux", "h264_compat", "hevc_save":
		return true
	}
	return false
}

// TranscodeExt 返回预设对应的输出容器扩展名。
func TranscodeExt(preset string) string {
	if preset == "h264_compat" {
		return ".mp4"
	}
	return ".mkv"
}

// TranscodeReport 记录转码后的复核结论。
type TranscodeReport struct {
	DurationMS      int64    `json:"duration_ms"`
	AudioStreams    int      `json:"audio_streams"`
	SubtitleStreams int      `json:"subtitle_streams"`
	Warnings        []string `json:"warnings,omitempty"`
}

// Transcode 以固定预设、受限线程执行离线转码到临时输出，完成后复核时长与流保留。
// 调用方负责空间预检与原子发布；本函数绝不修改源文件。
func (g *Generator) Transcode(ctx context.Context, src, dst, preset string, probe *Prober) (TranscodeReport, error) {
	if g.discovery != nil {
		return TranscodeReport{}, g.discovery
	}
	if !ValidTranscodePreset(preset) {
		return TranscodeReport{}, errors.New("转码预设无效")
	}
	var srcProbe, dstProbe ProbeResult
	var probeErr error
	if probe != nil && probe.Available() {
		srcProbe, probeErr = probe.ProbeFile(ctx, src)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	args := []string{"-nostdin", "-v", "error", "-y", "-i", src, "-map", "0", "-threads", "2"}
	switch preset {
	case "remux":
		args = append(args, "-c", "copy")
	case "h264_compat":
		args = append(args, "-c:v", "libx264", "-preset", "medium", "-crf", "20",
			"-c:a", "aac", "-b:a", "192k", "-c:s", "mov_text", "-movflags", "+faststart")
	case "hevc_save":
		args = append(args, "-c:v", "libx265", "-preset", "medium", "-crf", "28",
			"-c:a", "copy", "-c:s", "copy")
	}
	args = append(args, dst)
	cmd := exec.CommandContext(ctx, g.ffmpeg, args...)
	childproc.Configure(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return TranscodeReport{}, fmt.Errorf("转码失败: %w (%s)", err, msg)
	}
	report := TranscodeReport{}
	if probe != nil && probe.Available() {
		var err error
		dstProbe, err = probe.ProbeFile(ctx, dst)
		if err != nil {
			return report, fmt.Errorf("转码产物复核失败: %w", err)
		}
		report.DurationMS = dstProbe.DurationMS
		for _, st := range dstProbe.Streams {
			switch st.CodecType {
			case "audio":
				report.AudioStreams++
			case "subtitle":
				report.SubtitleStreams++
			}
		}
		if probeErr == nil && srcProbe.DurationMS > 0 && dstProbe.DurationMS > 0 {
			tolerance := max(int64(2000), srcProbe.DurationMS/50)
			diff := srcProbe.DurationMS - dstProbe.DurationMS
			if diff < 0 {
				diff = -diff
			}
			if diff > tolerance {
				return report, errors.New("转码产物时长偏差超出允许范围")
			}
		}
		if probeErr == nil {
			if len(srcProbe.AudioCodecs) > report.AudioStreams {
				return report, errors.New("转码产物丢失音轨，已拒绝发布")
			}
			if len(srcProbe.SubtitleStreams) > report.SubtitleStreams {
				return report, errors.New("转码产物丢失字幕流，已拒绝发布")
			}
		}
	} else {
		report.Warnings = append(report.Warnings, "缺少 ffprobe，未执行产物复核")
	}
	return report, nil
}
