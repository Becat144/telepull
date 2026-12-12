package childproc

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestF15Cancel(t *testing.T) {
	if os.Getenv("TG_TEST_BLOCK") == "1" {
		time.Sleep(time.Minute)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestF15Cancel$")
	cmd.Env = append(os.Environ(), "TG_TEST_BLOCK=1")
	Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := cmd.Wait(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatalf("未强制终止子进程 %v", err)
	}
}
