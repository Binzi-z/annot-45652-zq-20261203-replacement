package main

import (
	"container/heap"
	"sort"
)

// 引擎层全部是纯函数：给定同一批证据记录，无论以何种顺序提交，
// ComputeSummary / EvidenceAt 的输出完全一致。

// evaluateAt 评估件号 x 的状态。
//
// 规则（与消息到达顺序无关，只依赖当前记录集合）：
//  1. 没有任何覆盖 x 的回执          => uncovered
//  2. 覆盖 x 的回执观察类型一致       => 直接采用该类型（重复上报天然不重复计数）
//  3. 存在 clear/damage 分叉          => 找优先级最高的有效裁决：
//     - 裁决有效 ⇔ 当前所有覆盖 x 且与裁决类型相异的回执都在该裁决的 seen 中
//       （后来才到的相异分支不在 seen 里，裁决自动失效，该件重新待复查）
//  4. 没有有效裁决                    => pending_review
func evaluateAt(b *Batch, x int64) (status string, covering []*Observation, winning *Decision, unseenDisagree []string) {
	hasClear, hasDamage := false, false
	for _, o := range b.Observations {
		if o.Range.Contains(x) {
			covering = append(covering, o)
			switch o.Type {
			case ObsClear:
				hasClear = true
			case ObsDamage:
				hasDamage = true
			}
		}
	}
	if len(covering) == 0 {
		return StatusUncovered, covering, nil, nil
	}
	if !hasClear || !hasDamage {
		if hasClear {
			return StatusReleased, covering, nil, nil
		}
		return StatusRejected, covering, nil, nil
	}

	// 有分叉：在覆盖 x 的裁决中按确定性优先级挑选有效裁决。
	// 无时间戳输入时优先级只由裁决 id 字典序决定，保证顺序无关。
	cands := make([]*Decision, 0)
	for _, d := range b.Decisions {
		if d.Range.Contains(x) {
			cands = append(cands, d)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].ID < cands[j].ID })
	for _, d := range cands {
		disagree := unseenDisagreements(d, covering)
		if len(disagree) == 0 {
			if d.Type == ObsClear {
				return StatusReleased, covering, d, nil
			}
			return StatusRejected, covering, d, nil
		}
		// 继续尝试优先级更低的裁决（全部失败才待复查）
		if winning == nil {
			// 记录第一个（优先级最高的）无效裁决供证据展示
			unseenDisagree = disagree
			winning = d
		}
	}
	return StatusPending, covering, winning, unseenDisagree
}

// unseenDisagreements 返回覆盖 x、与裁决类型相异、且不在裁决 seen 中的回执 id。
func unseenDisagreements(d *Decision, covering []*Observation) []string {
	var out []string
	for _, o := range covering {
		if o.Type == d.Type {
			continue
		}
		if _, ok := d.seenSet[o.ID]; !ok {
			out = append(out, o.ID)
		}
	}
	sort.Strings(out)
	return out
}

// ---- 扫描线：把一维件号轴切成初等区间，每段内活动集合不变 ----

type obsEvent struct {
	at  int64
	add bool // true=进入, false=离开
	obs *Observation
}

type decEvent struct {
	at  int64
	add bool
	dec *Decision
}

// decisionHeap 按 id 字典序取最小（优先级最高）的最小堆。
type decisionHeap []*Decision

func (h decisionHeap) Len() int           { return len(h) }
func (h decisionHeap) Less(i, j int) bool { return h[i].ID < h[j].ID }
func (h decisionHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *decisionHeap) Push(x any)        { *h = append(*h, x.(*Decision)) }
func (h *decisionHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	*h = old[:n-1]
	return it
}

// activeStatus 扫描线在一个初等区间上的判定。
// activeDec 是当前仍活动的裁决集合：堆采用懒删除，只有弹出时才能丢弃
// 埋在堆内部的过期裁决，因此每个弹出项都必须先查活动集合。
func activeStatus(activeObs []*Observation, dh *decisionHeap, activeDec map[string]bool) (string, *Decision, []string) {
	hasClear, hasDamage := false, false
	for _, o := range activeObs {
		if o.Type == ObsClear {
			hasClear = true
		} else {
			hasDamage = true
		}
	}
	if len(activeObs) == 0 {
		return StatusUncovered, nil, nil
	}
	if !hasClear || !hasDamage {
		if hasClear {
			return StatusReleased, nil, nil
		}
		return StatusRejected, nil, nil
	}

	// 弹出堆顶直到遇到有效裁决；过期裁决直接丢弃，其余随后原样压回，
	// 每个初等区间结束后活动裁决仍全部在堆中，下一个区间可继续使用。
	var popped []*Decision
	var valid *Decision
	for dh.Len() > 0 {
		top := heap.Pop(dh).(*Decision)
		if !activeDec[top.ID] {
			continue // 懒删除：过期裁决，不再压回
		}
		popped = append(popped, top)
		if len(unseenDisagreements(top, activeObs)) == 0 {
			valid = top
			break
		}
	}
	// 逆序压回保持堆结构不变。
	for i := len(popped) - 1; i >= 0; i-- {
		heap.Push(dh, popped[i])
	}
	if valid != nil {
		if valid.Type == ObsClear {
			return StatusReleased, valid, nil
		}
		return StatusRejected, valid, nil
	}
	// 无有效裁决：优先级最高的无效裁决（=popped[0]）作为证据展示。
	if len(popped) > 0 {
		d := popped[0]
		return StatusPending, d, unseenDisagreements(d, activeObs)
	}
	return StatusPending, nil, nil
}

// ComputeSummary 计算批次（或窗口内）互不相交的最大连续段与精确总数。
// 复杂度 O(E log E)，E 为区间端点数；件号上限 1e12 也只操作端点，不开大数组。
func ComputeSummary(b *Batch, window *IntRange) Summary {
	coordSet := map[int64]struct{}{}
	addCoord := func(r IntRange) {
		coordSet[r.Lo] = struct{}{}
		coordSet[r.Hi+1] = struct{}{} // 半开变换，闭区间 [lo,hi] -> [lo, hi+1)
	}
	addCoord(b.Range)
	for _, o := range b.Observations {
		addCoord(o.Range)
	}
	for _, d := range b.Decisions {
		addCoord(d.Range)
	}
	coords := make([]int64, 0, len(coordSet))
	for c := range coordSet {
		coords = append(coords, c)
	}
	sort.Slice(coords, func(i, j int) bool { return coords[i] < coords[j] })

	obsAt := map[int64][]obsEvent{}
	decAt := map[int64][]decEvent{}
	for _, o := range b.Observations {
		obsAt[o.Range.Lo] = append(obsAt[o.Range.Lo], obsEvent{at: o.Range.Lo, add: true, obs: o})
		obsAt[o.Range.Hi+1] = append(obsAt[o.Range.Hi+1], obsEvent{at: o.Range.Hi + 1, add: false, obs: o})
	}
	for _, d := range b.Decisions {
		decAt[d.Range.Lo] = append(decAt[d.Range.Lo], decEvent{at: d.Range.Lo, add: true, dec: d})
		decAt[d.Range.Hi+1] = append(decAt[d.Range.Hi+1], decEvent{at: d.Range.Hi + 1, add: false, dec: d})
	}

	var activeObs []*Observation
	dh := &decisionHeap{}
	heap.Init(dh)
	// 活动裁决用集合辅助删除（堆采用懒删除：先标记，弹出时丢弃）。
	activeDec := map[string]bool{}

	type rawSeg struct {
		lo, hi int64
		status string
	}
	var raws []rawSeg

	for i := 0; i+1 < len(coords); i++ {
		c := coords[i]
		// 先处理离开再处理进入：同一坐标上旧区间结束、新区间开始，
		// 本初等区间 [c, next) 只包含从 c 起生效的记录。
		for _, ev := range obsAt[c] {
			if !ev.add {
				activeObs = removeObs(activeObs, ev.obs)
			}
		}
		for _, ev := range decAt[c] {
			if !ev.add {
				delete(activeDec, ev.dec.ID)
			}
		}
		for _, ev := range obsAt[c] {
			if ev.add {
				activeObs = append(activeObs, ev.obs)
			}
		}
		for _, ev := range decAt[c] {
			if ev.add {
				heap.Push(dh, ev.dec)
				activeDec[ev.dec.ID] = true
			}
		}
		// 懒清理堆顶已离开的裁决。
		for dh.Len() > 0 && !activeDec[(*dh)[0].ID] {
			heap.Pop(dh)
		}

		lo, hi := c, coords[i+1]-1
		if lo < b.Range.Lo {
			lo = b.Range.Lo
		}
		if hi > b.Range.Hi {
			hi = b.Range.Hi
		}
		if lo > hi {
			continue
		}
		// activeStatus 会 pop/push 堆；过期裁决在其内部按 activeDec 懒删除。
		status, _, _ := activeStatus(activeObs, dh, activeDec)
		raws = append(raws, rawSeg{lo: lo, hi: hi, status: status})
	}

	// 先在整批范围内合并相邻且同状态的初等区间 => 最大连续段。
	var merged []rawSeg
	for _, rs := range raws {
		if n := len(merged); n > 0 && merged[n-1].status == rs.status && merged[n-1].hi+1 == rs.lo {
			merged[n-1].hi = rs.hi
			continue
		}
		merged = append(merged, rs)
	}

	// 再按窗口裁剪（窗口只切段，不改变状态；裁剪后相邻同状态段仍保持合并性质）。
	var segs []Segment
	var counts Counts
	for _, m := range merged {
		lo, hi := m.lo, m.hi
		if window != nil {
			if hi < window.Lo || lo > window.Hi {
				continue
			}
			if lo < window.Lo {
				lo = window.Lo
			}
			if hi > window.Hi {
				hi = window.Hi
			}
		}
		length := hi - lo + 1
		segs = append(segs, Segment{Lo: lo, Hi: hi, Length: length, Status: m.status})
		addCount(&counts, m.status, length)
	}

	total := counts.Released + counts.Rejected + counts.Pending + counts.Uncovered
	return Summary{Batch: b.ID, Window: window, Segments: segs, Counts: counts, TotalItems: total}
}

func removeObs(s []*Observation, target *Observation) []*Observation {
	for i, o := range s {
		if o == target {
			return append(s[:i], s[i+1:]...)
		}
	}
	return s
}

func addCount(c *Counts, status string, n int64) {
	switch status {
	case StatusReleased:
		c.Released += n
	case StatusRejected:
		c.Rejected += n
	case StatusPending:
		c.Pending += n
	case StatusUncovered:
		c.Uncovered += n
	}
}
