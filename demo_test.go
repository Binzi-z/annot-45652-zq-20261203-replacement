package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// statusAt 测试辅助：直接取单件状态。
func statusAt(b *Batch, x int64) string {
	st, _, _, _ := evaluateAt(b, x)
	return st
}

// TestDemoAdjacentVsShared 演示一：相邻（只共享边界外的"贴边"）与共享一个件号的区别。
func TestDemoAdjacentVsShared(t *testing.T) {
	b, err := BatchFromRecords("demo1", IntRange{Lo: 1, Hi: 10}, []ObservationInput{
		// 相邻但不共享件号：[1,4] clear 与 [5,7] damage，边界 4/5 贴边。
		{ID: "S1", Device: "A", Range: IntRange{1, 4}, Type: ObsClear},
		{ID: "S2", Device: "B", Range: IntRange{5, 7}, Type: ObsDamage},
		// 共享一个件号：[8,9] clear 与 [9,10] damage 在件 9 上交叠。
		{ID: "S3", Device: "A", Range: IntRange{8, 9}, Type: ObsClear},
		{ID: "S4", Device: "B", Range: IntRange{9, 10}, Type: ObsDamage},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := ComputeSummary(b, nil)

	cases := map[int64]string{
		1: StatusReleased, 4: StatusReleased,
		5: StatusRejected, 7: StatusRejected,
		8: StatusReleased,
		9: StatusPending, // 共享件号 => 同一点上 clear/damage 分叉 => 待复查
		10: StatusRejected,
	}
	for x, want := range cases {
		if got := statusAt(b, x); got != want {
			t.Fatalf("件 %d 期望 %s，实际 %s", x, want, got)
		}
	}
	// 最大连续段：贴边的 [1,4] released 与 [5,7] rejected 各自独立不合并；
	// 件 9 单独成段（pending），把两侧同状态的段隔开。
	wantSegs := []Segment{
		{1, 4, 4, StatusReleased},
		{5, 7, 3, StatusRejected},
		{8, 8, 1, StatusReleased},
		{9, 9, 1, StatusPending},
		{10, 10, 1, StatusRejected},
	}
	if !segmentsEqual(sum.Segments, wantSegs) {
		t.Fatalf("相邻/共享件号分段错误：\n got %+v\nwant %+v", sum.Segments, wantSegs)
	}
	t.Logf("演示一 分段：%s", describeSegments(sum.Segments))
}

// TestDemoPartialDecisionAndLateBranch
// 演示二：裁决只盖住部分区间；迟到的相异分支使受影响区域重新待复查。
func TestDemoPartialDecisionAndLateBranch(t *testing.T) {
	br := IntRange{Lo: 1, Hi: 12}
	obs := []ObservationInput{
		{ID: "R1", Device: "A", Range: IntRange{1, 12}, Type: ObsClear},
		// 对同区间提出 damage 复检 => 全区间分叉。
		{ID: "R2", Device: "B", Range: IntRange{1, 12}, Type: ObsDamage, Rechecks: "R1"},
	}
	// 裁决只盖住 [3,6]（部分区间），seen 同时列出当时已见的两个分支。
	decs := []DecisionInput{
		{ID: "J1", Range: IntRange{3, 6}, Type: ObsDamage, Seen: []string{"R1", "R2"}},
	}
	b, err := BatchFromRecords("demo2", br, obs, decs)
	if err != nil {
		t.Fatal(err)
	}
	sum := ComputeSummary(b, nil)
	wantSegs := []Segment{
		{1, 2, 2, StatusPending},    // 分叉未被裁决覆盖
		{3, 6, 4, StatusRejected},   // 裁决有效 => damage 胜诉
		{7, 12, 6, StatusPending},   // 裁决范围之外，仍待复查
	}
	if !segmentsEqual(sum.Segments, wantSegs) {
		t.Fatalf("部分裁决分段错误：got %+v want %+v", sum.Segments, wantSegs)
	}
	if sum.Counts.Rejected != 4 || sum.Counts.Pending != 8 {
		t.Fatalf("部分裁决计数错误：%+v", sum.Counts)
	}

	// 迟到的相异分支：R3 只在 [5,9] 上主张 clear，且不在 J1 的 seen 中。
	// 裁决在 [5,6] 自动失效（重新待复查）；[7,9] 本来就待复查；[3,4] 不受影响。
	b.Observations["R3"] = &Observation{
		ID: "R3", Device: "A", Range: IntRange{5, 9}, Type: ObsClear, Rechecks: "R2",
	}
	b.cachedSummary = nil
	sum2 := ComputeSummary(b, nil)
	wantSegs2 := []Segment{
		{1, 2, 2, StatusPending},
		{3, 4, 2, StatusRejected}, // J1 仍然有效（迟到分支不覆盖这里）
		{5, 9, 5, StatusPending},  // [5,6] 被重新打开，[7,9] 本就待复查，合并
		{10, 12, 3, StatusPending},
	}
	// [5,9] 与 [10,12] 同为 pending 且贴边，实际合并为 [5,12]。
	wantSegs2 = []Segment{
		{1, 2, 2, StatusPending},
		{3, 4, 2, StatusRejected},
		{5, 12, 8, StatusPending},
	}
	if !segmentsEqual(sum2.Segments, wantSegs2) {
		t.Fatalf("迟到分支后分段错误：got %+v want %+v", sum2.Segments, wantSegs2)
	}

	ev := EvidenceAt(b, 5)
	if ev.Status != StatusPending ||
		!strings.Contains(ev.Reason, "J1") ||
		len(ev.Decisions) != 1 || ev.Decisions[0].Effective {
		t.Fatalf("件 5 证据应显示 J1 因未见 R3 而失效：%+v", ev)
	}
	ev3 := EvidenceAt(b, 3)
	if ev3.Status != StatusRejected || len(ev3.Decisions) != 1 || !ev3.Decisions[0].Effective {
		t.Fatalf("件 3 的 J1 应保持有效：%+v", ev3)
	}
	t.Logf("演示二 裁决后分段：%s", describeSegments(sum.Segments))
	t.Logf("演示二 迟到分支后分段：%s", describeSegments(sum2.Segments))
	t.Logf("演示二 件5理由：%s", ev.Reason)
}

// TestDemoHoleInMiddle 演示三：批次中部存在扫描空洞。
func TestDemoHoleInMiddle(t *testing.T) {
	b, err := BatchFromRecords("demo3", IntRange{Lo: 100, Hi: 130}, []ObservationInput{
		{ID: "L1", Device: "A", Range: IntRange{100, 110}, Type: ObsClear},
		{ID: "L2", Device: "B", Range: IntRange{120, 130}, Type: ObsDamage},
		// 111..119 完全没有回执 => 空洞
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := ComputeSummary(b, nil)
	wantSegs := []Segment{
		{100, 110, 11, StatusReleased},
		{111, 119, 9, StatusUncovered},
		{120, 130, 11, StatusRejected},
	}
	if !segmentsEqual(sum.Segments, wantSegs) {
		t.Fatalf("空洞分段错误：got %+v want %+v", sum.Segments, wantSegs)
	}
	if sum.Counts.Uncovered != 9 || sum.TotalItems != 31 {
		t.Fatalf("空洞计数错误：%+v", sum.Counts)
	}
	ev := EvidenceAt(b, 115)
	if ev.Status != StatusUncovered || len(ev.Receipts) != 0 {
		t.Fatalf("空洞件证据应无回执且为 uncovered：%+v", ev)
	}
	// 窗口查询切在空洞上。
	win := IntRange{Lo: 108, Hi: 122}
	wsum := ComputeSummary(b, &win)
	if wsum.Counts.Uncovered != 9 || wsum.Counts.Released != 3 || wsum.Counts.Rejected != 3 {
		t.Fatalf("跨空洞窗口计数错误：%+v", wsum.Counts)
	}
	t.Logf("演示三 分段：%s", describeSegments(sum.Segments))
}

// TestDemoSampleJSON 按 task/sample.json 的完整场景验证，并检查复检链与重发幂等。
func TestDemoSampleJSON(t *testing.T) {
	b, err := BatchFromRecords("sample", IntRange{Lo: 100, Hi: 119}, []ObservationInput{
		{ID: "A1", Device: "A", Range: IntRange{100, 108}, Type: ObsClear},
		{ID: "B1", Device: "B", Range: IntRange{108, 115}, Type: ObsDamage},
		{ID: "B2", Device: "B", Range: IntRange{114, 117}, Type: ObsDamage, Rechecks: "B1"},
		{ID: "A2", Device: "A", Range: IntRange{112, 113}, Type: ObsClear, Rechecks: "B1"},
	}, []DecisionInput{
		{ID: "J1", Range: IntRange{112, 114}, Type: ObsDamage, Seen: []string{"A2", "B2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{
		100: StatusReleased, 107: StatusReleased,
		108: StatusPending, // A1 clear 与 B1 damage 交叠，无裁决覆盖
		109: StatusRejected, 111: StatusRejected,
		112: StatusRejected, 113: StatusRejected, // J1 damage 胜诉，seen 已含 A2/B2
		114: StatusRejected, // J1 覆盖且 B1/B2 damage 与裁决同向
		115: StatusRejected, 117: StatusRejected,
		118: StatusUncovered, 119: StatusUncovered,
	}
	for x, st := range want {
		if got := statusAt(b, x); got != st {
			t.Fatalf("sample 件 %d 期望 %s 实际 %s", x, st, got)
		}
	}
	// A2 的复检链：B1(根) -> A2。
	ev := EvidenceAt(b, 112)
	var chain []string
	for _, r := range ev.Receipts {
		if r.ID == "A2" {
			for _, link := range r.Chain {
				chain = append(chain, link.ID)
			}
		}
	}
	if strings.Join(chain, "->") != "B1->A2" {
		t.Fatalf("A2 复检链错误：%v", chain)
	}
	if len(ev.Decisions) != 1 || !ev.Decisions[0].Effective || ev.Decisions[0].ID != "J1" {
		t.Fatalf("件 112 裁决链错误：%+v", ev.Decisions)
	}

	// 重发幂等：通过 Store 重复提交相同内容，计数增加但状态不变。
	store := NewStore()
	_, _ = store.CreateBatch(CreateBatchInput{ID: "sample", Range: IntRange{100, 119}})
	in := ObservationInput{ID: "A1", Device: "A", Range: IntRange{100, 108}, Type: ObsClear}
	o1, resend1, err := store.AddObservation("sample", in)
	if err != nil || resend1 {
		t.Fatalf("首次提交异常: %v %v", err, resend1)
	}
	o2, resend2, err := store.AddObservation("sample", in)
	if err != nil || !resend2 || o2.resends != 1 || o1 != o2 {
		t.Fatalf("重发未幂等: resend=%v resends=%d err=%v", resend2, o2.resends, err)
	}
	// 同回执改内容 => 409。
	bad := in
	bad.Type = ObsDamage
	if _, _, err := store.AddObservation("sample", bad); err != errConflict {
		t.Fatalf("同回执改内容应返回 conflict，实际 %v", err)
	}
}

// TestHTTPEndpoints 端到端走一遍 HTTP 层（用 ResponseRecorder，不绑定真实端口），
// 包括 409、重发幂等、上限 400 与窗口查询。
func TestHTTPEndpoints(t *testing.T) {
	srv := NewServer(NewStore())

	do := func(method, path string, body any) (int, map[string]any) {
		var reader io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			reader = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, reader)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out map[string]any
		if rec.Body.Len() > 0 {
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
		}
		return rec.Code, out
	}

	if code, _ := do(http.MethodPost, "/batches", CreateBatchInput{ID: "b", Range: IntRange{1, 20}}); code != 201 {
		t.Fatal("建批失败")
	}
	if code, _ := do(http.MethodPost, "/batches/b/scans", ObservationInput{
		ID: "X1", Device: "A", Range: IntRange{1, 10}, Type: ObsClear,
	}); code != 202 {
		t.Fatal("扫描提交失败")
	}
	if code, out := do(http.MethodPost, "/batches/b/scans", ObservationInput{
		ID: "X1", Device: "A", Range: IntRange{1, 10}, Type: ObsDamage,
	}); code != 409 || !strings.Contains(out["error"].(string), "复检") {
		t.Fatalf("改内容应 409 并提示复检，实际 %d %v", code, out)
	}
	if code, out := do(http.MethodPost, "/batches/b/scans", ObservationInput{
		ID: "X1", Device: "A", Range: IntRange{1, 10}, Type: ObsClear,
	}); code != 202 || out["resends"].(float64) != 1 {
		t.Fatalf("重发应 202 且 resends=1，实际 %d %v", code, out)
	}
	if code, _ := do(http.MethodPost, "/batches/b/scans", ObservationInput{
		ID: "X2", Device: "B", Range: IntRange{5, 10}, Type: ObsDamage,
	}); code != 202 {
		t.Fatal("分叉扫描提交失败")
	}
	if code, _ := do(http.MethodPost, "/batches/b/decisions", DecisionInput{
		ID: "D1", Range: IntRange{5, 8}, Type: ObsClear, Seen: []string{"X1", "X2"},
	}); code != 202 {
		t.Fatal("裁决提交失败")
	}
	// 超出 1e12 上限 => 400。
	if code, _ := do(http.MethodPost, "/batches", CreateBatchInput{
		ID: "big", Range: IntRange{0, MaxItem + 1},
	}); code != 400 {
		t.Fatalf("超上限应 400，实际 %d", code)
	}
	// 复检引用不存在的父回执 => 400。
	if code, _ := do(http.MethodPost, "/batches/b/scans", ObservationInput{
		ID: "X3", Device: "A", Range: IntRange{1, 2}, Type: ObsDamage, Rechecks: "GHOST",
	}); code != 400 {
		t.Fatalf("幽灵父回执应 400，实际 %d", code)
	}

	code, out := do(http.MethodGet, "/batches/b/summary", nil)
	if code != 200 {
		t.Fatalf("汇总查询失败: %d %v", code, out)
	}
	raw, _ := json.Marshal(out)
	var sum Summary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.TotalItems != 20 {
		t.Fatalf("HTTP 汇总总件数错误：%d", sum.TotalItems)
	}

	code, out = do(http.MethodGet, "/batches/b/summary?window=4-9", nil)
	if code != 200 {
		t.Fatalf("窗口查询失败: %d %v", code, out)
	}
	raw, _ = json.Marshal(out)
	var winSum Summary
	if err := json.Unmarshal(raw, &winSum); err != nil {
		t.Fatal(err)
	}
	if winSum.TotalItems != 6 {
		t.Fatalf("窄窗口总件数错误：%d", winSum.TotalItems)
	}

	code, out = do(http.MethodGet, "/batches/b/items/6", nil)
	if code != 200 {
		t.Fatalf("单件查询失败: %d %v", code, out)
	}
	raw, _ = json.Marshal(out)
	var ev EvidenceResponse
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Status != StatusReleased || len(ev.Receipts) != 2 || len(ev.Decisions) != 1 {
		t.Fatalf("件 6 证据错误：%+v", ev)
	}
	if code, _ = do(http.MethodGet, "/batches/ghost/summary", nil); code != 404 {
		t.Fatalf("不存在的批次应 404，实际 %d", code)
	}
}

func segmentsEqual(a, b []Segment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func describeSegments(segs []Segment) string {
	var sb strings.Builder
	for i, s := range segs {
		if i > 0 {
			sb.WriteString(" | ")
		}
		sb.WriteString(itoaSeg(s.Lo) + "..")
		sb.WriteString(itoaSeg(s.Hi) + "(" + s.Status + ")")
	}
	return sb.String()
}

func itoaSeg(x int64) string {
	if x == 0 {
		return "0"
	}
	neg := x < 0
	if neg {
		x = -x
	}
	var b [24]byte
	i := len(b)
	for x > 0 {
		i--
		b[i] = byte('0' + x%10)
		x /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
