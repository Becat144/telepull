package downloader

import (
	"context"
	"database/sql"
	"errors"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var errDriveMissing = errors.New("原网盘账号不可用，请恢复该账号后重试")

// 重试、重启和改选订阅时优先沿用首次领取的账号。缺失账号仍返回绑定 ID，
// 交由直传流程显式报错，不能把它当作本地下载。
func (d *Downloader) destination(cfg drive.Config, a store.Task) (string, error) {
	if d.Drive == nil {
		return "", nil
	}
	row, err := d.DB.Setting(drive.BindingKey(a.ID))
	if err == nil {
		if row.Value == "" {
			return "", errors.New("网盘任务绑定损坏")
		}
		if row.Value == drive.LocalDestination {
			return "", nil
		}
		return row.Value, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return cfg.SourceDestination(a.SourceID)
}

func (d *Downloader) cloudTask(a store.Task) (bool,error) {
	cfg,err:=d.driveConfig()
	if err!=nil{return false,err}
	id,err:=d.destination(cfg,a)
	return id!="",err
}

// 领取后重新读取当前授权，避免使用已断开连接的凭据。
func (d *Downloader) beginDrive(ctx context.Context, id string, a store.Task) (*drive.Upload,error) {
	cfg,err:=d.driveConfig()
	if err!=nil{return nil,err}
	for _,account:=range cfg.Accounts {
		if account.ID==id {
			return d.Drive.Begin(ctx,account,a)
		}
	}
	return nil,errDriveMissing
}

func (d *Downloader) driveConfig() (drive.Config, error) {
	if d.Drive == nil {
		return drive.Config{}, nil
	}
	return d.Drive.Load()
}

// 云端已确认后在一个事务内更新任务与索引，避免恢复逻辑拿远程地址查本地磁盘。
func (d *Downloader) commitDrive(ctx context.Context, a store.Task, u *drive.Upload) error {
	if u == nil || u.SHA == "" {
		return errors.New("网盘未确认完整文件")
	}
	f := a.Fence()
	e := d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.Verify(f, a.FileSize, u.SHA); e != nil {
			return e
		}
		if e := tx.SetIntent(f, u.Path(), "", 0); e != nil {
			return e
		}
		if e := tx.Published(f, u.Path()); e != nil {
			return e
		}
		if e := tx.Complete(f); e != nil {
			return e
		}
		if e:=u.Complete(tx);e!=nil{return e}
		return tx.DeleteSetting(drive.BindingKey(a.ID))
	})
	if e == nil && d.OnTaskCompleted != nil {
		task, err := d.DB.Task(a.ID)
		src, srcErr := d.DB.Source(a.SourceID)
		if err == nil && srcErr == nil {
			d.OnTaskCompleted(task, src)
		}
	}
	return e
}
