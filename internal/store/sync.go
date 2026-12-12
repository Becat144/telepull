package store

func (r queries) PendingCount() (int, error) {
	return get[int](r, "SELECT count(*) FROM download_tasks WHERE status='pending'")
}

func (tx *Tx) PollAt(id, watermark, now int64) error {
	return changed(tx.db.Exec("UPDATE sources SET watermark_initialized=1,last_seen_msg_id=max(last_seen_msg_id,?),last_polled_at=?,updated_at=unixepoch() WHERE id=?", watermark, now, id))
}

func (tx *Tx) SaveGroupAt(g *MediaGroup, now int64) error {
	fresh := g.ID == 0
	if err := tx.SaveGroup(g); err != nil {
		return err
	}
	return tx.exec("UPDATE pending_media_groups SET last_seen_at=?,first_seen_at=CASE WHEN ? THEN ? ELSE first_seen_at END WHERE id=?", now, fresh, now, g.ID)
}

// CatchUp 将积压源保留在到期队列中，避免等待长轮询周期时提前刷新跨段合集。
func (tx *Tx) CatchUp(id, end int64) error {
	return changed(tx.db.Exec("UPDATE sources SET last_seen_msg_id=?,last_polled_at=NULL,updated_at=unixepoch() WHERE id=? AND watermark_initialized=1 AND last_seen_msg_id<?", end, id, end))
}

func (tx *Tx) PauseAccount(id int64, reason string) error {
	if e := tx.exec("UPDATE sources SET enabled=0 WHERE account_id=?", id); e != nil {
		return e
	}
	if e := tx.exec("UPDATE scan_jobs SET status='paused' WHERE status IN ('running','backpressure') AND source_id IN (SELECT id FROM sources WHERE account_id=?)", id); e != nil {
		return e
	}
	return tx.exec("UPDATE download_tasks SET status='paused',pause_reason=? WHERE account_id=? AND status IN ('pending','downloading','moving') AND pause_reason='none'", reason, id)
}
