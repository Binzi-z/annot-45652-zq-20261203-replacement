package main

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Batch 一个盘点批次的全部证据。所有写入经 Store 级互斥保护。
type Batch struct {
	ID           string
	Range        IntRange
	Observations map[string]*Observation // 回执号不可变，同号同内容视为重发
	Decisions    map[string]*Decision

	// 缓存：任一新证据到达即失效；汇总/查询走纯函数 ComputeSummary。
	cachedSummary *Summary
}

func newBatch(id string, r IntRange) *Batch {
	return &Batch{
		ID:           id,
		Range:        r,
		Observations: map[string]*Observation{},
		Decisions:    map[string]*Decision{},
	}
}

// Store 全部批次的内存存储，仅依赖标准库。
type Store struct {
	mu     sync.RWMutex
	batches map[string]*Batch
}

func NewStore() *Store {
	return &Store{batches: map[string]*Batch{}}
}

var (
	errNotFound = errors.New("批次不存在")
	errConflict = errors.New("回执号已存在但内容不同；修改内容必须提交引用原回执的复检记录")
)

func validateRange(r IntRange) error {
	if r.Lo < 0 || r.Hi < 0 {
		return errors.New("件号不能为负数")
	}
	if r.Lo > r.Hi {
		return errors.New("区间下界不能大于上界")
	}
	if r.Hi > MaxItem {
		return fmt.Errorf("件号超过上限 %d", MaxItem)
	}
	return nil
}

// CreateBatch 建立批次；件号覆盖闭区间 Range。
func (s *Store) CreateBatch(in CreateBatchInput) (*Batch, error) {
	if in.ID == "" {
		return nil, errors.New("批次 id 不能为空")
	}
	if err := validateRange(in.Range); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.batches[in.ID]; ok {
		return nil, fmt.Errorf("批次 %q 已存在", in.ID)
	}
	b := newBatch(in.ID, in.Range)
	s.batches[in.ID] = b
	return b, nil
}

// GetBatch 只读取出批次（返回指针；调用方必须在 Store 锁保护下使用，
// 或像 HTTP 层那样立刻在锁内完成计算）。
func (s *Store) GetBatch(id string) (*Batch, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.batches[id]
	return b, ok
}

// AddObservation 接收原始扫描或复检。
// 相同回执号且内容完全一致 => 重发（幂等，计数 +1）。
// 相同回执号但内容不同   => 409，要求改走复检。
func (s *Store) AddObservation(batchID string, in ObservationInput) (*Observation, bool /*重发*/, error) {
	if in.ID == "" {
		return nil, false, errors.New("回执 id 不能为空")
	}
	if in.Device == "" {
		return nil, false, errors.New("设备编号 device 不能为空")
	}
	if !validType(in.Type) {
		return nil, false, fmt.Errorf("观察类型必须是 %q 或 %q", ObsClear, ObsDamage)
	}
	if err := validateRange(in.Range); err != nil {
		return nil, false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.batches[batchID]
	if !ok {
		return nil, false, errNotFound
	}
	if !b.Range.Overlaps(in.Range) || in.Range.Lo < b.Range.Lo || in.Range.Hi > b.Range.Hi {
		return nil, false, fmt.Errorf("扫描区间 %d..%d 超出批次范围 %d..%d",
			in.Range.Lo, in.Range.Hi, b.Range.Lo, b.Range.Hi)
	}
	if existing, dup := b.Observations[in.ID]; dup {
		candidate := Observation{ID: in.ID, Device: in.Device, Range: in.Range, Type: in.Type, Rechecks: in.Rechecks}
		if existing.contentEqual(candidate) {
			existing.resends++
			return existing, true, nil
		}
		return nil, false, errConflict
	}
	if in.Rechecks != "" {
		parent, ok := b.Observations[in.Rechecks]
		if !ok {
			return nil, false, fmt.Errorf("复检引用的父回执 %q 不存在（父回执必须先入库）", in.Rechecks)
		}
		if !parent.Range.Overlaps(in.Range) {
			return nil, false, fmt.Errorf("复检区间 %d..%d 与父回执 %q 的区间 %d..%d 不相交",
				in.Range.Lo, in.Range.Hi, in.Rechecks, parent.Range.Lo, parent.Range.Hi)
		}
		if err := s.checkCycle(b, in.Rechecks, in.ID); err != nil {
			return nil, false, err
		}
	}
	obs := &Observation{
		ID:       in.ID,
		Device:   in.Device,
		Range:    in.Range,
		Type:     in.Type,
		Rechecks: in.Rechecks,
	}
	b.Observations[in.ID] = obs
	b.cachedSummary = nil
	return obs, false, nil
}

// checkCycle 保证复检引用链不成环。
func (s *Store) checkCycle(b *Batch, parentID, newID string) error {
	seen := map[string]bool{newID: true}
	cur := parentID
	for cur != "" {
		if seen[cur] {
			return fmt.Errorf("复检引用链在 %q 处成环", cur)
		}
		seen[cur] = true
		o, ok := b.Observations[cur]
		if !ok {
			return fmt.Errorf("复检链上的回执 %q 不存在", cur)
		}
		cur = o.Rechecks
	}
	return nil
}

// AddDecision 接收复查裁决。seen 必须全部指向已入库的回执，
// 且每条与裁决区间相交。裁决在某件是否有效由评估时的实时分支集合决定。
func (s *Store) AddDecision(batchID string, in DecisionInput) (*Decision, bool, error) {
	if in.ID == "" {
		return nil, false, errors.New("裁决 id 不能为空")
	}
	if !validType(in.Type) {
		return nil, false, fmt.Errorf("裁决类型必须是 %q 或 %q", ObsClear, ObsDamage)
	}
	if err := validateRange(in.Range); err != nil {
		return nil, false, err
	}
	if len(in.Seen) == 0 {
		return nil, false, errors.New("裁决必须给出 seen 分支列表（裁决只覆盖已经看到的分支）")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.batches[batchID]
	if !ok {
		return nil, false, errNotFound
	}
	if in.Range.Lo < b.Range.Lo || in.Range.Hi > b.Range.Hi {
		return nil, false, fmt.Errorf("裁决区间 %d..%d 超出批次范围 %d..%d",
			in.Range.Lo, in.Range.Hi, b.Range.Lo, b.Range.Hi)
	}
	if existing, dup := b.Decisions[in.ID]; dup {
		candidate := Decision{ID: in.ID, Range: in.Range, Type: in.Type, Seen: in.Seen}
		if existing.contentEqual(candidate) {
			existing.resends++
			return existing, true, nil
		}
		return nil, false, errConflict
	}
	seenSet := make(map[string]struct{}, len(in.Seen))
	for _, sid := range in.Seen {
		if _, ok := b.Observations[sid]; !ok {
			return nil, false, fmt.Errorf("seen 中的回执 %q 不存在（裁决只覆盖已经看到的分支）", sid)
		}
		if !b.Observations[sid].Range.Overlaps(in.Range) {
			return nil, false, fmt.Errorf("seen 回执 %q 的区间与裁决区间 %d..%d 不相交",
				sid, in.Range.Lo, in.Range.Hi)
		}
		if _, dup := seenSet[sid]; dup {
			return nil, false, fmt.Errorf("seen 列表中的回执 %q 重复", sid)
		}
		seenSet[sid] = struct{}{}
	}
	d := &Decision{
		ID:      in.ID,
		Range:   in.Range,
		Type:    in.Type,
		Seen:    append([]string(nil), in.Seen...),
		seenSet: seenSet,
	}
	b.Decisions[in.ID] = d
	b.cachedSummary = nil
	return d, false, nil
}

// Snapshot 返回批次证据的深拷贝，供顺序无关测试在锁外反复重放。
func (s *Store) Snapshot(batchID string) (*Batch, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.batches[batchID]
	if !ok {
		return nil, false
	}
	cp := newBatch(b.ID, b.Range)
	for k, o := range b.Observations {
		oc := *o
		cp.Observations[k] = &oc
	}
	for k, d := range b.Decisions {
		dc := *d
		dc.Seen = append([]string(nil), d.Seen...)
		dc.seenSet = make(map[string]struct{}, len(d.seenSet))
		for sk := range d.seenSet {
			dc.seenSet[sk] = struct{}{}
		}
		cp.Decisions[k] = &dc
	}
	return cp, true
}

// BatchFromRecords 由完整记录集合直接构造批次（测试/对拍用，不经过 HTTP）。
// 记录必须已按父先子后、seen 先裁决的顺序排好。
func BatchFromRecords(id string, r IntRange, obs []ObservationInput, decs []DecisionInput) (*Batch, error) {
	b := newBatch(id, r)
	for _, in := range obs {
		if in.ID == "" || in.Device == "" || !validType(in.Type) {
			return nil, errors.New("非法观察记录")
		}
		if err := validateRange(in.Range); err != nil {
			return nil, err
		}
		if _, dup := b.Observations[in.ID]; dup {
			return nil, fmt.Errorf("回执 %q 重复", in.ID)
		}
		if in.Rechecks != "" {
			parent, ok := b.Observations[in.Rechecks]
			if !ok {
				return nil, fmt.Errorf("复检 %q 的父回执 %q 未先出现", in.ID, in.Rechecks)
			}
			if !parent.Range.Overlaps(in.Range) {
				return nil, fmt.Errorf("复检 %q 区间 %d..%d 与父回执 %q 的区间 %d..%d 不相交",
					in.ID, in.Range.Lo, in.Range.Hi, in.Rechecks, parent.Range.Lo, parent.Range.Hi)
			}
		}
		b.Observations[in.ID] = &Observation{
			ID: in.ID, Device: in.Device, Range: in.Range, Type: in.Type, Rechecks: in.Rechecks,
		}
	}
	for _, in := range decs {
		seenSet := make(map[string]struct{}, len(in.Seen))
		for _, sid := range in.Seen {
			o, ok := b.Observations[sid]
			if !ok {
				return nil, fmt.Errorf("裁决 %q 的 seen 回执 %q 不存在", in.ID, sid)
			}
			if !o.Range.Overlaps(in.Range) {
				return nil, fmt.Errorf("裁决 %q 的 seen 回执 %q 与裁决区间 %d..%d 不相交",
					in.ID, sid, in.Range.Lo, in.Range.Hi)
			}
			seenSet[sid] = struct{}{}
		}
		b.Decisions[in.ID] = &Decision{
			ID: in.ID, Range: in.Range, Type: in.Type,
			Seen: append([]string(nil), in.Seen...), seenSet: seenSet,
		}
	}
	return b, nil
}

// SortedObservationIDs 回执按 id 排序，保证输出确定性。
func (b *Batch) SortedObservationIDs() []string {
	ids := make([]string, 0, len(b.Observations))
	for id := range b.Observations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (b *Batch) SortedDecisionIDs() []string {
	ids := make([]string, 0, len(b.Decisions))
	for id := range b.Decisions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
