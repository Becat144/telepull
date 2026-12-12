package store

// RecoveryTasks 包含上次尚未清理来源文件的已提交任务。
func (r queries) RecoveryTasks() ([]Task, error) {
	return list[Task](r, `SELECT * FROM download_tasks WHERE status IN ('downloading','moving','completed','pending') OR
(status='paused' AND pause_reason='storage_unavailable') ORDER BY id`)
}

func (tx *Tx) RestartDownload(f Fence) error {
	return tx.update(f, `status=CASE WHEN pause_reason='user' THEN 'paused' ELSE 'pending' END,pause_reason=CASE WHEN pause_reason='user' THEN 'user' ELSE 'none' END,batch_id=NULL,downloaded_bytes=0,
download_verified_at=NULL,verified_size=0,verified_sha256='',publish_state='',staging_path='',intended_final_path='',final_path='',nfo_generated=0,poster_generated=0`,
		"status IN ('moving','downloading') OR (status='paused' AND pause_reason='storage_unavailable')")
}

func (tx *Tx) RestoreStorage(f Fence) error {
	return tx.update(f, `status=CASE WHEN publish_state='committed' THEN 'completed' WHEN download_verified_at IS NULL THEN 'pending' ELSE 'moving' END,pause_reason='none'`, "status='paused' AND pause_reason='storage_unavailable'")
}

func (tx *Tx) StorageUnavailable(f Fence) error {
	return tx.update(f, "status='paused',pause_reason='storage_unavailable'", "status IN ('moving','downloading','pending')")
}

func (tx *Tx) Republish(f Fence) error {
	return tx.update(f, "publish_state='intent_persisted',final_path=''", "status='moving' AND publish_state IN ('published','assets_done')")
}

func (tx *Tx) RequeueInterrupted(f Fence) error {
	return tx.update(f, "priority=max(priority,1),status='pending',batch_id=NULL,downloaded_bytes=0", "status='downloading'")
}

func (tx *Tx) SoftPause(f Fence) error {
	return tx.update(f, "pause_reason='user'", "status='downloading'")
}

func (tx *Tx) ClearSoftPause(f Fence) error {
	return tx.update(f, "pause_reason='none'", "status='downloading'")
}
