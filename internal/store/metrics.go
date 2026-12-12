package store

func (r queries) SearchDialogs(q string, limit, offset int) ([]Dialog, int, error) {
	const where = ` FROM tg_dialogs_cache WHERE instr(lower(title||' '||username||' '||peer_key),lower(?1))>0`
	count, e := get[int](r, "SELECT count(*)"+where, q)
	if e != nil {
		return nil, 0, e
	}
	rows, e := list[Dialog](r, "SELECT *"+where+" ORDER BY peer_type='saved' DESC,title,peer_key LIMIT ?2 OFFSET ?3", q, limit, offset)
	if rows == nil {
		rows = []Dialog{}
	}
	return rows, count, e
}
func (r queries) SearchAudit(q string, limit, offset int) ([]AuditLog, int, error) {
	const where = ` FROM audit_logs WHERE instr(lower(category||' '||level||' '||message||' '||detail_json),lower(?1))>0`
	count, e := get[int](r, "SELECT count(*)"+where, q)
	if e != nil {
		return nil, 0, e
	}
	rows, e := list[AuditLog](r, "SELECT *"+where+" ORDER BY id DESC LIMIT ?2 OFFSET ?3", q, limit, offset)
	if rows == nil {
		rows = []AuditLog{}
	}
	return rows, count, e
}
func (r queries) RunnableScans() ([]ScanJob, error) {
	return list[ScanJob](r, "SELECT * FROM scan_jobs WHERE status IN ('running','backpressure') ORDER BY id")
}
func (r queries) RecentTasks() ([]Task, error) {
	rows, e := list[Task](r, "SELECT * FROM download_tasks WHERE status='completed' ORDER BY completed_at DESC,id DESC LIMIT 8")
	if rows == nil {
		rows = []Task{}
	}
	return rows, e
}
func (r queries) TaskCounts() (map[string]int, error) {
	type counter struct {
		Status string
		N      int
	}
	rows, e := list[counter](r, "SELECT status,count(*) AS n FROM download_tasks GROUP BY status")
	counts := map[string]int{"pending": 0, "downloading": 0, "moving": 0, "paused": 0, "completed": 0, "cancelled": 0, "failed": 0}
	for _, row := range rows {
		counts[row.Status] = row.N
	}
	return counts, e
}

type Transfer struct {
	ID         int64  `db:"id" json:"task_id"`
	Status     string `db:"status" json:"status"`
	Downloaded int64  `db:"downloaded_bytes" json:"downloaded_bytes"`
	Size       int64  `db:"file_size" json:"file_size"`
}

func (r queries) Transfers() ([]Transfer, error) {
	return list[Transfer](r, "SELECT id,status,downloaded_bytes,file_size FROM download_tasks WHERE status IN ('downloading','moving')")
}
func (r queries) DiskPaused() (int, error) {
	return get[int](r, "SELECT count(*) FROM download_tasks WHERE status='paused' AND pause_reason IN ('storage_unavailable','disk_low')")
}
