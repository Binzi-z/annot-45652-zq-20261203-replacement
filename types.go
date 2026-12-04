package main

import (
	"encoding/json"
	"errors"
)

// 件号上限：一万亿（10^12），全部件号用 int64 表示。
const MaxItem int64 = 1_000_000_000_000

const (
	ObsClear  = "clear"  // 放行观察
	ObsDamage = "damage" // 打回观察（破箱、褪色等）
)

const (
	StatusReleased = "released"       // 已放行：clear 观察且无未裁决分叉
	StatusRejected = "rejected"       // 已打回：damage 观察且无未裁决分叉
	StatusPending  = "pending_review" // 待复查：存在尚未裁决的分叉
	StatusUncovered = "uncovered"     // 批次范围内无任何扫描覆盖
)

// Observation 一条扫描或复检回执。复检通过 Rechecks 引用父回执。
// Device/ID/Range/Type/Rechecks 是不可变语义内容；同回执同内容即重发。
type Observation struct {
	ID       string   `json:"id"`
	Device   string   `json:"device"`
	Range    IntRange `json:"range"`
	Type     string   `json:"type"`
	Rechecks string   `json:"rechecks,omitempty"` // 父回执号；空表示原始扫描

	resends int // 收到过多少次相同内容的重发（不参与语义比较）
}

// contentEqual 比较不可变语义内容；重发计数不参与比较。
func (o Observation) contentEqual(other Observation) bool {
	return o.ID == other.ID &&
		o.Device == other.Device &&
		o.Range == other.Range &&
		o.Type == other.Type &&
		o.Rechecks == other.Rechecks
}

// Decision 一条复查裁决。裁决只在 Seen 列表覆盖当前所有相异分支的件上有效，
// 因此迟到的相异分支会自动使该件重新进入待复查。
type Decision struct {
	ID    string   `json:"id"`
	Range IntRange `json:"range"`
	Type  string   `json:"type"`
	Seen  []string `json:"seen"`

	seenSet map[string]struct{}
	resends int
}

func (d Decision) contentEqual(other Decision) bool {
	if d.ID != other.ID || d.Range != other.Range || d.Type != other.Type ||
		len(d.Seen) != len(other.Seen) {
		return false
	}
	for i := range d.Seen {
		if d.Seen[i] != other.Seen[i] {
			return false
		}
	}
	return true
}

// IntRange 闭区间 [Lo, Hi]，件号为整数。
type IntRange struct {
	Lo int64 `json:"lo"`
	Hi int64 `json:"hi"`
}

// UnmarshalJSON 同时接受 {"lo":..,"hi":..} 和 [lo, hi] 两种 JSON 写法。
func (r *IntRange) UnmarshalJSON(data []byte) error {
	var arr []int64
	if err := json.Unmarshal(data, &arr); err == nil {
		if len(arr) != 2 {
			return errors.New("range 必须是恰好两个整数 [lo, hi]")
		}
		r.Lo, r.Hi = arr[0], arr[1]
		return nil
	}
	type plain IntRange
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*r = IntRange(p)
	return nil
}

// Contains x 是否落在闭区间内。
func (r IntRange) Contains(x int64) bool { return x >= r.Lo && x <= r.Hi }

// Overlaps 两个闭区间是否相交（共享一个件号即相交）。
func (r IntRange) Overlaps(o IntRange) bool { return r.Lo <= o.Hi && o.Lo <= r.Hi }

// Length 闭区间包含的件数。
func (r IntRange) Length() int64 { return r.Hi - r.Lo + 1 }

func validType(t string) bool { return t == ObsClear || t == ObsDamage }

// Segment 汇总输出中的一个最大连续同状态段。
type Segment struct {
	Lo     int64  `json:"lo"`
	Hi     int64  `json:"hi"`
	Length int64  `json:"length"`
	Status string `json:"status"`
}

// Summary 整批或窗口的分段汇总；各状态精确总数 = 段长度之和。
type Summary struct {
	Batch      string    `json:"batch"`
	Window     *IntRange `json:"window,omitempty"`
	Segments   []Segment `json:"segments"`
	Counts     Counts    `json:"counts"`
	TotalItems int64     `json:"total_items"`
}

type Counts struct {
	Released int64 `json:"released"`
	Rejected int64 `json:"rejected"`
	Pending  int64 `json:"pending_review"`
	Uncovered int64 `json:"uncovered"`
}

// ObservationInput POST /batches/{id}/scans 请求体。
type ObservationInput struct {
	ID       string   `json:"id"`
	Device   string   `json:"device"`
	Range    IntRange `json:"range"`
	Type     string   `json:"type"`
	Rechecks string   `json:"rechecks,omitempty"`
}

// DecisionInput POST /batches/{id}/decisions 请求体。
type DecisionInput struct {
	ID    string   `json:"id"`
	Range IntRange `json:"range"`
	Type  string   `json:"type"`
	Seen  []string `json:"seen"`
}

// CreateBatchInput POST /batches 请求体。
type CreateBatchInput struct {
	ID    string   `json:"id"`
	Range IntRange `json:"range"`
}

type apiError struct {
	Error string `json:"error"`
}

type acceptedResp struct {
	Accepted bool   `json:"accepted"`
	ID       string `json:"id"`
	Resends  int    `json:"resends,omitempty"`
	Note     string `json:"note,omitempty"`
}
