package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// sampleFile 与 task/sample.json 的磁盘格式严格对齐。
type sampleFile struct {
	Batch     []int64            `json:"batch"`
	Scans     []ObservationInput `json:"scans"`
	Decisions []DecisionInput    `json:"decisions"`
}

// TestLoadSampleJSON 直接读取交付物中的 sample.json，验证 JSON 兼容与整体判定。
func TestLoadSampleJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("task", "sample.json"))
	if err != nil {
		t.Skipf("sample.json 不可读: %v", err)
	}
	var f sampleFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("sample.json 解析失败: %v", err)
	}
	if len(f.Batch) != 2 || f.Batch[0] != 100 || f.Batch[1] != 119 {
		t.Fatalf("batch 字段解析错误: %v", f.Batch)
	}
	// IntRange 的自定义 Unmarshal 应已把 [lo, hi] 数组解析为区间。
	if f.Scans[0].Range != (IntRange{Lo: 100, Hi: 108}) {
		t.Fatalf("数组型 range 解析错误: %+v", f.Scans[0].Range)
	}
	if f.Scans[2].Rechecks != "B1" || f.Decisions[0].Seen[0] != "A2" {
		t.Fatalf("rechecks/seen 字段解析错误")
	}

	b, err := BatchFromRecords("sample-file", IntRange{Lo: f.Batch[0], Hi: f.Batch[1]}, f.Scans, f.Decisions)
	if err != nil {
		t.Fatal(err)
	}
	sum := ComputeSummary(b, nil)
	if sum.TotalItems != 20 {
		t.Fatalf("sample 批次总件数应为 20，实际 %d", sum.TotalItems)
	}
	// J1 裁决 damage 覆盖 112..114；108 是 A1/B1 交叠且无裁决 => pending。
	cases := map[int64]string{
		100: StatusReleased,
		108: StatusPending,
		112: StatusRejected,
		114: StatusRejected,
		118: StatusUncovered,
	}
	for x, want := range cases {
		if got := statusAt(b, x); got != want {
			t.Fatalf("sample 件 %d 期望 %s 实际 %s", x, want, got)
		}
	}
}
