package store

import "testing"

func TestAssetPageRanges(t *testing.T) {
	s := openTest(t)
	for i, path := range []string{"a", "b", "c", "d"} {
		check(t, s.UpsertAsset(ctx, &Asset{AccountID: 1, FinalPath: path, Size: int64(i + 1), Caption: "#旅行"}))
	}
	f := AssetPageFilter{AccountID: 1, Tag: "旅行", MinSize: 2, MaxSize: 4, Limit: 1, Offset: 1}
	rows, total, err := s.AssetPage(f)
	check(t, err)
	if total != 2 || len(rows) != 1 || rows[0].Size != 2 {
		t.Fatalf("分页筛选错误 %d %v", total, rows)
	}
	f.CursorID = rows[0].ID + 1
	f.CreatedFrom = rows[0].CreatedAt
	rows, total, err = s.AssetPage(f)
	check(t, err)
	if total != 2 || len(rows) != 1 || rows[0].Size != 2 {
		t.Fatalf("游标筛选错误 %d %v", total, rows)
	}
	f.CreatedFrom = 1 << 40
	_, total, err = s.AssetPage(f)
	check(t, err)
	if total != 0 {
		t.Fatal("未来时间应无匹配结果")
	}
}
