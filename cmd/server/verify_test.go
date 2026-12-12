package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
)

func TestVerifyOffline(t *testing.T) {
	root := cliEnv(t)
	share := t.TempDir()
	t.Setenv("TRIM_DATA_SHARE_PATHS", share)
	raw := filepath.Join(root, "raw.json")
	body := `{"id":7,"messages":[{"id":2,"raw":{"ID":2,"PeerID":{"ChannelID":7},"Message":"PRIVATE_SENTINEL","Media":{"Document":{"ID":91000000000000007,"DCID":4,"Size":4,"Attributes":[{"Duration":12,"W":12,"H":22}]}}}}]}`
	if err := os.WriteFile(raw, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err := verifyTDL(context.Background(), []string{"--raw", raw, "--target", share}, &buf)
	if err == nil {
		t.Fatal("缺少 tdl 不应返回成功")
	}
	var report verifyReport
	if err = json.Unmarshal(buf.Bytes(), &report); err != nil || len(report.Checks) != 18 || report.Verdict == "GO" || strings.Contains(buf.String(), "PRIVATE_SENTINEL") {
		t.Fatal(err, buf.String())
	}
	for i, v := range report.Checks {
		if v.ID != i+1 || v.Status == "" || v.Name == "" || v.Manual == "" {
			t.Fatal(v)
		}
	}
	if !strings.Contains(report.Checks[0].Detail, "视频 1") || !strings.Contains(report.Checks[14].Detail, "fsync") || report.Checks[16].Status != "partial" {
		t.Fatal(buf.String())
	}
	if entries, err := os.ReadDir(share); err != nil || len(entries) != 0 {
		t.Fatal("共享目录残留", err, entries)
	}
	buf.Reset()
	_ = verifyTDL(context.Background(), []string{"--format", "markdown", "--ffmpeg", filepath.Join(root, "missing")}, &buf)
	if !strings.Contains(buf.String(), "| 18 |") || !strings.Contains(buf.String(), "待人工") {
		t.Fatal(buf.String())
	}
}

func TestOwnerLock(t *testing.T) {
	cliEnv(t)
	c, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	f, err := lockOwner(c.PkgVar)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if second, err := lockOwner(c.PkgVar); err == nil {
		second.Close()
		t.Fatal("同时取得会话锁")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := lockOwner(c.PkgVar)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestBatchProbe(t *testing.T) {
	dir := t.TempDir()
	m := mock.New()
	req, err := prepareBatch(context.Background(), m, dir, []string{"channel:1/2", "chat:2/2"})
	if err != nil || len(req.ManifestFiles) != 2 || len(req.Items) != 2 || req.Items[0].Path == req.Items[1].Path {
		t.Fatal(req, err)
	}
	r := newReport()
	r.probeBatch(context.Background(), m, req)
	if r.Verdict == "NO-GO" || !strings.Contains(r.Checks[11].Detail, "完成 2") {
		t.Fatal(r.Checks[11])
	}
	for _, list := range [][]string{{"channel:1/1"}, {"channel:1/2", "channel:1/2"}, {"bogus/2"}, {"chat:2/-1"}} {
		if _, err = prepareBatch(context.Background(), m, t.TempDir(), list); err == nil {
			t.Fatal("不应接受无效下载参数", list)
		}
	}
}

func TestVerifyRejectsInvalidInputs(t *testing.T) {
	root := cliEnv(t)
	target := t.TempDir()
	t.Setenv("TRIM_DATA_SHARE_PATHS", root)
	var buf bytes.Buffer
	if err := verifyTDL(context.Background(), []string{"--target", target, "--ffmpeg", filepath.Join(root, "missing")}, &buf); err == nil {
		t.Fatal("越权目录实测应失败")
	}
	var report verifyReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil || len(report.Checks) != 18 || report.Checks[14].Status != "failed" {
		t.Fatal(err, buf.String())
	}
	if report.Checks[6].Status != "degraded" {
		t.Fatal("ffmpeg 缺失应支持降级", report.Checks[6])
	}
	if _, err := readRawSample(filepath.Join(root, "missing")); err == nil {
		t.Fatal("缺少样本仍返回成功")
	}
	if err := verifyTDL(context.Background(), []string{"--format", "xml"}, &buf); err == nil {
		t.Fatal("无效格式")
	}
}
