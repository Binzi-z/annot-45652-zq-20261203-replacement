package main

import (
	"fmt"
	"math/rand"
	"sort"
	"testing"
	"time"
)

// bruteWindowCounts 独立的暴力窗口对拍：不使用引擎的扫描线/堆，
// 仅按需求文字逐规则判定；用排序端点评扫，使压测窗口不必逐件全量扫描。
// 同时返回窗口内的初等段（lo,hi,status），可直接与引擎段逐段核对。
type bruteSeg struct {
	lo, hi int64
	status string
}

func bruteWindow(b *Batch, win IntRange) (Counts, []bruteSeg) {
	coordSet := map[int64]struct{}{}
	addC := func(r IntRange) {
		if r.Hi < win.Lo || r.Lo > win.Hi {
			return
		}
		lo := r.Lo
		if lo < win.Lo {
			lo = win.Lo
		}
		hi := r.Hi
		if hi > win.Hi {
			hi = win.Hi
		}
		coordSet[lo] = struct{}{}
		coordSet[hi+1] = struct{}{}
	}
	addC(b.Range)
	for _, o := range b.Observations {
		addC(o.Range)
	}
	for _, d := range b.Decisions {
		addC(d.Range)
	}
	coords := make([]int64, 0, len(coordSet))
	for c := range coordSet {
		coords = append(coords, c)
	}
	sort.Slice(coords, func(i, j int) bool { return coords[i] < coords[j] })

	activeObs := map[string]*Observation{}
	activeDec := map[string]*Decision{}
	// 预聚合每个坐标上的进入/离开事件。
	obsEnter := map[int64][]*Observation{}
	obsLeave := map[int64][]*Observation{}
	decEnter := map[int64][]*Decision{}
	decLeave := map[int64][]*Decision{}
	for _, o := range b.Observations {
		if o.Range.Hi < win.Lo || o.Range.Lo > win.Hi {
			continue
		}
		enter := o.Range.Lo
		if enter < win.Lo {
			enter = win.Lo
		}
		leave := o.Range.Hi + 1
		if leave > win.Hi+1 {
			leave = win.Hi + 1
		}
		obsEnter[enter] = append(obsEnter[enter], o)
		obsLeave[leave] = append(obsLeave[leave], o)
	}
	for _, d := range b.Decisions {
		if d.Range.Hi < win.Lo || d.Range.Lo > win.Hi {
			continue
		}
		enter := d.Range.Lo
		if enter < win.Lo {
			enter = win.Lo
		}
		leave := d.Range.Hi + 1
		if leave > win.Hi+1 {
			leave = win.Hi + 1
		}
		decEnter[enter] = append(decEnter[enter], d)
		decLeave[leave] = append(decLeave[leave], d)
	}

	var counts Counts
	var segs []bruteSeg
	flush := func(lo, hi int64, status string) {
		if lo > hi {
			return
		}
		n := hi - lo + 1
		addCount(&counts, status, n)
		if m := len(segs); m > 0 && segs[m-1].status == status && segs[m-1].hi+1 == lo {
			segs[m-1].hi = hi
		} else {
			segs = append(segs, bruteSeg{lo: lo, hi: hi, status: status})
		}
	}

	for i := 0; i+1 < len(coords); i++ {
		c := coords[i]
		for _, o := range obsLeave[c] {
			delete(activeObs, o.ID)
		}
		for _, d := range decLeave[c] {
			delete(activeDec, d.ID)
		}
		for _, o := range obsEnter[c] {
			activeObs[o.ID] = o
		}
		for _, d := range decEnter[c] {
			activeDec[d.ID] = d
		}
		lo, hi := c, coords[i+1]-1
		if lo < win.Lo {
			lo = win.Lo
		}
		if hi > win.Hi {
			hi = win.Hi
		}
		if lo > hi {
			continue
		}
		flush(lo, hi, bruteEvaluate(activeObs, activeDec))
	}
	return counts, segs
}

// bruteEvaluate 完全按需求文字直写的判定，不引用引擎内部任何函数。
func bruteEvaluate(obs map[string]*Observation, decs map[string]*Decision) string {
	hasClear, hasDamage := false, false
	var covering []*Observation
	for _, o := range obs {
		covering = append(covering, o)
		if o.Type == ObsClear {
			hasClear = true
		} else {
			hasDamage = true
		}
	}
	if len(covering) == 0 {
		return StatusUncovered
	}
	if !hasClear || !hasDamage {
		if hasClear {
			return StatusReleased
		}
		return StatusRejected
	}
	ids := make([]string, 0, len(decs))
	for id := range decs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		d := decs[id]
		ok := true
		for _, o := range covering {
			if o.Type != d.Type {
				if _, seen := d.seenSet[o.ID]; !seen {
					ok = false
					break
				}
			}
		}
		if ok {
			if d.Type == ObsClear {
				return StatusReleased
			}
			return StatusRejected
		}
	}
	return StatusPending
}

// TestStressSparseBatch 数万个稀疏区间：整批汇总精确性 + 窄区间查询对拍 + 1e12 尺度。
func TestStressSparseBatch(t *testing.T) {
	const nObs = 40000
	const nDec = 4000
	rng := rand.New(rand.NewSource(987654321))

	// 件号空间 0..1e12；区间短、端点随机 => 相对 1e12 高度稀疏。
	span := MaxItem
	obsIn := make([]ObservationInput, nObs)
	usedIDs := map[string]bool{}
	uniqueID := func(prefix string, i int) string {
		id := fmt.Sprintf("%s%06d", prefix, i)
		for usedIDs[id] {
			id = id + "x"
		}
		usedIDs[id] = true
		return id
	}
	for i := 0; i < nObs; i++ {
		lo := rng.Int63n(span - 100)
		hi := lo + int64(rng.Intn(50)) // 短区间，平均长度 ~25
		obsIn[i] = ObservationInput{
			ID:     uniqueID("R", i),
			Device: []string{"gun-A", "gun-B"}[rng.Intn(2)],
			Range:  IntRange{Lo: lo, Hi: hi},
			Type:   pickType(rng),
		}
	}
	// 约 5% 记录挂为复检，父记录必须早于自身且区间相交（重新落点到父区间附近）。
	for i := 1; i < nObs; i++ {
		if rng.Intn(20) == 0 {
			p := obsIn[rng.Intn(i)]
			lo := p.Range.Lo + int64(rng.Intn(3))
			if lo > p.Range.Hi {
				lo = p.Range.Lo
			}
			hi := lo + int64(rng.Intn(40))
			if hi > span-1 {
				hi = span - 1
			}
			obsIn[i].Rechecks = p.ID
			obsIn[i].Range = IntRange{Lo: lo, Hi: hi}
			obsIn[i].Type = pickType(rng)
		}
	}

	decIn := make([]DecisionInput, 0, nDec)
	for i := 0; i < nDec; i++ {
		// 以一条回执为锚点构造裁决区间，保证 seen 中的回执都与裁决区间相交。
		anchor := obsIn[rng.Intn(nObs)]
		lo := anchor.Range.Lo
		hi := lo + int64(rng.Intn(30))
		if hi > span-1 {
			hi = span - 1
		}
		dr := IntRange{Lo: lo, Hi: hi}
		k := 1 + rng.Intn(4)
		seenSet := map[string]struct{}{anchor.ID: {}}
		for tries := 0; len(seenSet) < k && tries < 200; tries++ {
			cand := obsIn[rng.Intn(nObs)]
			if cand.Range.Overlaps(dr) {
				seenSet[cand.ID] = struct{}{}
			}
		}
		seen := make([]string, 0, len(seenSet))
		for id := range seenSet {
			seen = append(seen, id)
		}
		decIn = append(decIn, DecisionInput{
			ID:    uniqueID("J", i),
			Range: dr,
			Type:  pickType(rng),
			Seen:  seen,
		})
	}

	b, err := BatchFromRecords("stress", IntRange{Lo: 0, Hi: span}, obsIn, decIn)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Observations) != nObs || len(b.Decisions) != nDec {
		t.Fatalf("记录数量异常: obs=%d dec=%d", len(b.Observations), len(b.Decisions))
	}

	// 整批汇总：段互不相交且长度合计恰好等于批件数（1e12+1），计数自洽。
	start := time.Now()
	sum := ComputeSummary(b, nil)
	engineElapsed := time.Since(start)
	var segTotal int64
	for i, s := range sum.Segments {
		if s.Length != s.Hi-s.Lo+1 {
			t.Fatalf("段长度字段错误: %+v", s)
		}
		if i > 0 {
			prev := sum.Segments[i-1]
			if prev.Hi+1 != s.Lo || prev.Status == s.Status {
				t.Fatalf("最大连续段性质被破坏，位置 %d: %+v %+v", i, prev, s)
			}
		}
		segTotal += s.Length
	}
	if segTotal != span+1 {
		t.Fatalf("段长度合计 %d != 批件数 %d", segTotal, span+1)
	}
	c := sum.Counts
	if c.Released+c.Rejected+c.Pending+c.Uncovered != span+1 {
		t.Fatalf("状态总数不自洽: %+v", c)
	}
	// 稀疏性：绝大多数件无覆盖。
	coveredRatio := float64(c.Released+c.Rejected+c.Pending) / float64(span+1)
	if coveredRatio > 0.01 {
		t.Fatalf("稀疏假设失效，覆盖率 %f", coveredRatio)
	}

	// 整批与独立暴力扫掠对拍：计数与逐段（含段边界）都必须一致。
	bruteCounts, bruteSegs := bruteWindow(b, b.Range)
	if bruteCounts != c {
		t.Fatalf("整批计数与暴力不符: 引擎 %+v 暴力 %+v", c, bruteCounts)
	}
	if len(bruteSegs) != len(sum.Segments) {
		t.Fatalf("整批段数不符: 引擎 %d 暴力 %d", len(sum.Segments), len(bruteSegs))
	}
	for i, s := range sum.Segments {
		bs := bruteSegs[i]
		if s.Lo != bs.lo || s.Hi != bs.hi || s.Status != bs.status {
			t.Fatalf("段 %d 不符: 引擎 %+v 暴力 %+v", i, s, bs)
		}
	}
	t.Logf("压测: %d 回执 %d 裁决 => %d 段（引擎耗时 %s）；released=%d rejected=%d pending=%d uncovered=%d (覆盖率 %.4f%%)",
		nObs, nDec, len(sum.Segments), engineElapsed,
		c.Released, c.Rejected, c.Pending, c.Uncovered, coveredRatio*100)

	// 窄区间查询对拍：300 个随机窗口，计数与段边界逐段核对独立暴力扫掠。
	for trial := 0; trial < 300; trial++ {
		lo := rng.Int63n(span - 2000)
		winLen := int64(1 + rng.Intn(500))
		win := IntRange{Lo: lo, Hi: lo + winLen - 1}
		wsum := ComputeSummary(b, &win)
		bc, bsegs := bruteWindow(b, win)

		if wsum.Counts != bc {
			t.Fatalf("窗口 %d..%d 窄窗查询与暴力结果不符: %+v vs %+v", win.Lo, win.Hi, wsum.Counts, bc)
		}
		if len(bsegs) != len(wsum.Segments) {
			t.Fatalf("窗口 %d..%d 段数不符: 引擎 %d 暴力 %d", win.Lo, win.Hi, len(wsum.Segments), len(bsegs))
		}
		var lens int64
		for i, s := range wsum.Segments {
			lens += s.Length
			bs := bsegs[i]
			if s.Lo != bs.lo || s.Hi != bs.hi || s.Status != bs.status {
				t.Fatalf("窗口 %d..%d 段 %d 不符: 引擎 %+v 暴力 %+v", win.Lo, win.Hi, i, s, bs)
			}
		}
		if lens != win.Length() {
			t.Fatalf("窗口 %d..%d 段长度合计 %d != %d", win.Lo, win.Hi, lens, win.Length())
		}
	}

	// 单件证据查询：随机抽样 200 件，状态必须与逐件暴力一致且证据结构完整。
	for trial := 0; trial < 200; trial++ {
		x := rng.Int63n(span)
		ev := EvidenceAt(b, x)
		if want := bruteStatus(b, x); ev.Status != want {
			t.Fatalf("件 %d 证据状态 %s 与暴力 %s 不符", x, ev.Status, want)
		}
		for _, r := range ev.Receipts {
			if len(r.Chain) == 0 || r.Chain[len(r.Chain)-1].ID != r.ID {
				t.Fatalf("件 %d 回执 %s 复检链不完整", x, r.ID)
			}
		}
	}
}

// TestLargeItemIDs 直接验证 1e12 边界件号可以正常建批、扫描与汇总。
func TestLargeItemIDs(t *testing.T) {
	b, err := BatchFromRecords("edge", IntRange{Lo: MaxItem - 5, Hi: MaxItem}, []ObservationInput{
		{ID: "E1", Device: "A", Range: IntRange{MaxItem - 5, MaxItem}, Type: ObsClear},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := ComputeSummary(b, nil)
	if len(sum.Segments) != 1 || sum.Segments[0].Status != StatusReleased || sum.Segments[0].Length != 6 {
		t.Fatalf("1e12 边界汇总错误: %+v", sum.Segments)
	}
	if statusAt(b, MaxItem) != StatusReleased {
		t.Fatal("1e12 件本身应可评估")
	}
}
