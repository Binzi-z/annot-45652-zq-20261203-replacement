package main

import (
	"math/rand"
	"reflect"
	"testing"
)

// bruteStatus 逐件暴力计算：完全按需求文字直写，作为扫描线引擎的独立参考。
func bruteStatus(b *Batch, x int64) string {
	var covering []*Observation
	hasClear, hasDamage := false, false
	for _, o := range b.Observations {
		if o.Range.Contains(x) {
			covering = append(covering, o)
			if o.Type == ObsClear {
				hasClear = true
			} else {
				hasDamage = true
			}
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
	// 分叉：找一个有效裁决（seen 覆盖全部相异分支），id 最小者优先。
	var ids []string
	for id, d := range b.Decisions {
		if d.Range.Contains(x) {
			ids = append(ids, id)
		}
	}
	sortStringsSmall(ids)
	for _, id := range ids {
		d := b.Decisions[id]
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

func sortStringsSmall(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}

// crossCheck 用暴力实现对拍扫描线汇总：逐件状态、段划分、精确总数。
func crossCheck(t *testing.T, b *Batch) {
	t.Helper()
	sum := ComputeSummary(b, nil)

	// 1) 逐件状态一致，且段与段之间互不相交、最大、覆盖全批。
	var expectCounts Counts
	x := b.Range.Lo
	idx := 0
	for ; x <= b.Range.Hi; x++ {
		want := bruteStatus(b, x)
		addCount(&expectCounts, want, 1)

		if idx >= len(sum.Segments) {
			t.Fatalf("段数量不足，件 %d 无段可归属", x)
		}
		seg := sum.Segments[idx]
		if x < seg.Lo || x > seg.Hi {
			t.Fatalf("件 %d 不属于当前段 %d..%d(%s)", x, seg.Lo, seg.Hi, seg.Status)
		}
		if seg.Status != want {
			t.Fatalf("件 %d 状态 %s，扫描线给出段 %d..%d 的 %s", x, want, seg.Lo, seg.Hi, seg.Status)
		}
		if x == seg.Hi {
			idx++
		}
	}
	if idx != len(sum.Segments) {
		t.Fatalf("段未被完全遍历：剩余 %d 段", len(sum.Segments)-idx)
	}

	// 2) 相邻段必须状态不同（最大连续段性质），且首尾贴合批次范围。
	for i, seg := range sum.Segments {
		if seg.Length != seg.Hi-seg.Lo+1 {
			t.Fatalf("段 %d..%d 长度字段错误", seg.Lo, seg.Hi)
		}
		if i > 0 && sum.Segments[i-1].Hi+1 != seg.Lo {
			t.Fatalf("段之间存在缝隙或乱序：%d..%d 后接 %d..%d",
				sum.Segments[i-1].Lo, sum.Segments[i-1].Hi, seg.Lo, seg.Hi)
		}
		if i > 0 && sum.Segments[i-1].Status == seg.Status {
			t.Fatalf("相邻同状态段未合并：%d..%d 与 %d..%d",
				sum.Segments[i-1].Lo, sum.Segments[i-1].Hi, seg.Lo, seg.Hi)
		}
	}
	if sum.Segments[0].Lo != b.Range.Lo || sum.Segments[len(sum.Segments)-1].Hi != b.Range.Hi {
		t.Fatalf("段未覆盖完整批次范围")
	}

	// 3) 精确总数一致，且各状态计数之和 = 段长度之和 = 批件数。
	if sum.Counts != expectCounts {
		t.Fatalf("计数不一致：引擎 %+v 暴力 %+v", sum.Counts, expectCounts)
	}
	batchSize := b.Range.Length()
	if sum.TotalItems != batchSize {
		t.Fatalf("总件数 %d 不等于批次大小 %d", sum.TotalItems, batchSize)
	}
	totalByStatus := sum.Counts.Released + sum.Counts.Rejected + sum.Counts.Pending + sum.Counts.Uncovered
	if totalByStatus != batchSize {
		t.Fatalf("状态计数之和 %d 不等于批次大小 %d", totalByStatus, batchSize)
	}
}

// genRandomBatch 生成小范围随机批次，刻意制造交叠、重复、分叉与裁决。
func genRandomBatch(rng *rand.Rand, batchID string, span int64) (*Batch, []ObservationInput, []DecisionInput) {
	br := IntRange{Lo: 0, Hi: span - 1}
	var obs []ObservationInput
	n := 20 + rng.Intn(40)
	devices := []string{"gun-A", "gun-B"}
	for i := 0; i < n; i++ {
		lo := rng.Int63n(span)
		hi := lo + int64(rng.Intn(5))
		if hi >= span {
			hi = span - 1
		}
		t := ObsClear
		if rng.Intn(2) == 0 {
			t = ObsDamage
		}
		obs = append(obs, ObservationInput{
			ID:     idName("R", i),
			Device: devices[rng.Intn(2)],
			Range:  IntRange{Lo: lo, Hi: hi},
			Type:   t,
		})
	}
	// 一部分记录改成复检：引用已生成的父记录，区间重新落点到与父区间相交。
	for i := 1; i < len(obs); i++ {
		if rng.Intn(3) == 0 {
			parent := obs[rng.Intn(i)]
			obs[i].Rechecks = parent.ID
			obs[i].Type = pickType(rng) // 可能与父相同（不构成分叉）也可能相异
			obs[i].Device = devices[rng.Intn(2)]
			plen := parent.Range.Hi - parent.Range.Lo + 1
			lo := parent.Range.Lo + rng.Int63n(plen) // lo 落在父区间内 => 必然相交
			hi := lo + int64(rng.Intn(5))
			if hi >= span {
				hi = span - 1
			}
			obs[i].Range = IntRange{Lo: lo, Hi: hi}
		}
	}
	// 裁决：随机区间 + 随机 seen（只挑与裁决区间相交的回执）。
	var decs []DecisionInput
	nd := rng.Intn(8)
	for i := 0; i < nd; i++ {
		lo := rng.Int63n(span)
		hi := lo + int64(rng.Intn(4))
		if hi >= span {
			hi = span - 1
		}
		dr := IntRange{Lo: lo, Hi: hi}
		k := 1 + rng.Intn(3)
		seen := map[string]bool{}
		for tries := 0; len(seen) < k && tries < 50; tries++ {
			cand := obs[rng.Intn(len(obs))]
			if cand.Range.Overlaps(dr) {
				seen[cand.ID] = true
			}
		}
		if len(seen) == 0 { // 小范围内兜底：扫出第一条相交记录
			for _, cand := range obs {
				if cand.Range.Overlaps(dr) {
					seen[cand.ID] = true
					break
				}
			}
		}
		if len(seen) == 0 {
			continue // 该点无任何回执，无法构造合法裁决
		}
		var seenList []string
		for id := range seen {
			seenList = append(seenList, id)
		}
		decs = append(decs, DecisionInput{
			ID:    idName("J", i),
			Range: dr,
			Type:  pickType(rng),
			Seen:  seenList,
		})
	}
	b, err := BatchFromRecords(batchID, br, obs, decs)
	if err != nil {
		panic(err) // 测试生成器自身的问题，直接失败
	}
	return b, obs, decs
}

func pickType(rng *rand.Rand) string {
	if rng.Intn(2) == 0 {
		return ObsClear
	}
	return ObsDamage
}

func idName(prefix string, i int) string {
	return prefix + "-" + itoaPad(i)
}

func itoaPad(i int) string {
	if i < 10 {
		return "00" + string(rune('0'+i))
	}
	if i < 100 {
		return "0" + string(rune('0'+i/10)) + string(rune('0'+i%10))
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

// TestDifferentialSmallRange 小范围逐件暴力对拍，多组随机批次。
func TestDifferentialSmallRange(t *testing.T) {
	rng := rand.New(rand.NewSource(20261205))
	for iter := 0; iter < 200; iter++ {
		span := int64(8 + rng.Intn(40))
		b, _, _ := genRandomBatch(rng, "diff", span)
		crossCheck(t, b)

		// 随机窗口查询同样对拍。
		for w := 0; w < 5; w++ {
			lo := rng.Int63n(span)
			hi := lo + int64(rng.Intn(int(span-lo)))
			win := IntRange{Lo: lo, Hi: hi}
			winSum := ComputeSummary(b, &win)
			var brute Counts
			for x := lo; x <= hi; x++ {
				addCount(&brute, bruteStatus(b, x), 1)
			}
			if winSum.Counts != brute {
				t.Fatalf("窗口 %d..%d 计数不一致：%+v vs %+v", lo, hi, winSum.Counts, brute)
			}
			// 窗口段长度之和必须等于窗口件数。
			var lens int64
			for _, seg := range winSum.Segments {
				lens += seg.Length
			}
			if lens != win.Length() {
				t.Fatalf("窗口段长度之和 %d != 窗口件数 %d", lens, win.Length())
			}
		}
	}
}

// TestOrderIndependence 同一记录集合以不同 HTTP 到达顺序提交，汇总与单件证据必须相同。
func TestOrderIndependence(t *testing.T) {
	rng := rand.New(rand.NewSource(424242))
	for iter := 0; iter < 50; iter++ {
		span := int64(10 + rng.Intn(30))
		_, obsIn, decIn := genRandomBatch(rng, "ord", span)

		build := func(observeOrder, decideOrder []int) *Batch {
			store := NewStore()
			br := IntRange{Lo: 0, Hi: span - 1}
			if _, err := store.CreateBatch(CreateBatchInput{ID: "ord", Range: br}); err != nil {
				t.Fatal(err)
			}
			// 观察记录按拓扑序提交：父先于子；同层顺序由 observeOrder 打乱。
			submitted := map[string]bool{}
			pending := append([]ObservationInput(nil), obsIn...)
			for len(submitted) < len(pending) {
				progress := false
				for _, idx := range observeOrder {
					if idx < 0 || idx >= len(pending) || submitted[pending[idx].ID] {
						continue
					}
					in := pending[idx]
					if in.Rechecks != "" && !submitted[in.Rechecks] {
						continue
					}
					if _, _, err := store.AddObservation("ord", in); err != nil {
						t.Fatalf("提交观察 %s 失败: %v", in.ID, err)
					}
					submitted[in.ID] = true
					progress = true
				}
				if !progress {
					for _, in := range pending {
						if !submitted[in.ID] {
							t.Logf("未提交 %s rechecks=%q 父已提交=%v", in.ID, in.Rechecks, submitted[in.Rechecks])
						}
					}
					t.Fatal("观察记录拓扑提交无法推进，生成器有环")
				}
			}
			// 裁决在所有观察之后提交，seen 引用必然已存在；裁决之间互相独立可任意乱序。
			for _, idx := range decideOrder {
				if _, _, err := store.AddDecision("ord", decIn[idx]); err != nil {
					t.Fatalf("提交裁决 %s 失败: %v", decIn[idx].ID, err)
				}
			}
			b, _ := store.GetBatch("ord")
			return b
		}

		baseOrder := make([]int, len(obsIn))
		for i := range baseOrder {
			baseOrder[i] = i
		}
		decOrder := make([]int, len(decIn))
		for i := range decOrder {
			decOrder[i] = i
		}
		baseline := ComputeSummary(build(baseOrder, decOrder), nil)
		baseEvidence := map[int64]EvidenceResponse{}
		bb := build(baseOrder, decOrder)
		for x := int64(0); x < span; x++ {
			baseEvidence[x] = EvidenceAt(bb, x)
		}

		for trial := 0; trial < 4; trial++ {
			oo := rng.Perm(len(obsIn))
			dj := rng.Perm(len(decIn))
			b2 := build(oo, dj)
			got := ComputeSummary(b2, nil)
			if !reflect.DeepEqual(got, baseline) {
				t.Fatalf("迭代 %d 试验 %d：乱序提交改变了汇总结果", iter, trial)
			}
			for x := int64(0); x < span; x++ {
				if ev := EvidenceAt(b2, x); !reflect.DeepEqual(ev, baseEvidence[x]) {
					t.Fatalf("迭代 %d 试验 %d：件 %d 的证据随到达顺序变化", iter, trial, x)
				}
			}
		}
	}
}
