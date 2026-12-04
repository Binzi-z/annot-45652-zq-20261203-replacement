package main

import (
	"fmt"
	"sort"
)

// ReceiptEvidence 参与单件决定的一条回执及其复检链。
type ReceiptEvidence struct {
	ID       string   `json:"id"`
	Device   string   `json:"device"`
	Range    IntRange `json:"range"`
	Type     string   `json:"type"`
	Rechecks string   `json:"rechecks,omitempty"`
	Resends  int      `json:"resends"`
	// Chain 从原始扫描（根）到本回执的完整复检链，含本回执。
	Chain []ChainLink `json:"chain"`
}

type ChainLink struct {
	ID       string `json:"id"`
	Device   string `json:"device"`
	Type     string `json:"type"`
	Rechecks string `json:"rechecks,omitempty"`
}

// DecisionEvidence 覆盖该件的一条裁决及其当前有效性。
type DecisionEvidence struct {
	ID                 string   `json:"id"`
	Range              IntRange `json:"range"`
	Type               string   `json:"type"`
	Seen               []string `json:"seen"`
	Resends            int      `json:"resends"`
	Effective          bool     `json:"effective"`
	UnseenDisagreements []string `json:"unseen_disagreements,omitempty"`
}

// EvidenceResponse 单件证据查询结果。
type EvidenceResponse struct {
	Batch    string             `json:"batch"`
	Item     int64              `json:"item"`
	InBatch  bool               `json:"in_batch"`
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Receipts []ReceiptEvidence  `json:"receipts"`
	Decisions []DecisionEvidence `json:"decisions"`
}

// buildChain 沿 rechecks 指针回溯到根，再反转为 根 -> 当前回执。
func buildChain(b *Batch, id string) []ChainLink {
	var rev []ChainLink
	cur := id
	for cur != "" {
		o, ok := b.Observations[cur]
		if !ok {
			break
		}
		rev = append(rev, ChainLink{ID: o.ID, Device: o.Device, Type: o.Type, Rechecks: o.Rechecks})
		cur = o.Rechecks
	}
	chain := make([]ChainLink, len(rev))
	for i, link := range rev {
		chain[len(rev)-1-i] = link
	}
	return chain
}

// EvidenceAt 单件证据：状态、参与决定的回执（含复检链）、裁决链（含有效性）。
func EvidenceAt(b *Batch, x int64) EvidenceResponse {
	resp := EvidenceResponse{Batch: b.ID, Item: x, InBatch: b.Range.Contains(x)}
	if !resp.InBatch {
		resp.Status = "out_of_batch"
		resp.Reason = fmt.Sprintf("件号 %d 不在批次范围 %d..%d 内", x, b.Range.Lo, b.Range.Hi)
		return resp
	}

	status, covering, winner, unseen := evaluateAt(b, x)
	resp.Status = status

	// 覆盖该件的回执，按 id 排序输出；每条附带完整复检链。
	ids := make([]string, 0, len(covering))
	for _, o := range covering {
		ids = append(ids, o.ID)
	}
	sort.Strings(ids)
	hasClear, hasDamage := false, false
	for _, id := range ids {
		o := b.Observations[id]
		if o.Type == ObsClear {
			hasClear = true
		} else {
			hasDamage = true
		}
		resp.Receipts = append(resp.Receipts, ReceiptEvidence{
			ID: o.ID, Device: o.Device, Range: o.Range, Type: o.Type,
			Rechecks: o.Rechecks, Resends: o.resends, Chain: buildChain(b, o.ID),
		})
	}

	// 覆盖该件的全部裁决，按优先级（id 字典序）输出，标注当前是否有效。
	var decs []*Decision
	for _, d := range b.Decisions {
		if d.Range.Contains(x) {
			decs = append(decs, d)
		}
	}
	sort.Slice(decs, func(i, j int) bool { return decs[i].ID < decs[j].ID })
	for _, d := range decs {
		bad := unseenDisagreements(d, covering)
		resp.Decisions = append(resp.Decisions, DecisionEvidence{
			ID: d.ID, Range: d.Range, Type: d.Type, Seen: append([]string(nil), d.Seen...),
			Resends: d.resends, Effective: len(bad) == 0, UnseenDisagreements: bad,
		})
	}

	switch {
	case len(covering) == 0:
		resp.Reason = fmt.Sprintf("件号 %d 在批次 %d..%d 内但没有任何扫描覆盖（批次空洞）", x, b.Range.Lo, b.Range.Hi)
	case !hasClear || !hasDamage:
		want := ObsClear
		word := "放行"
		if hasDamage {
			want = ObsDamage
			word = "打回"
		}
		resp.Reason = fmt.Sprintf("覆盖该件的 %d 条回执观察一致（%s），无分叉，判定为%s",
			len(covering), want, word)
	case winner != nil && len(unseen) == 0:
		word := "放行"
		if winner.Type == ObsDamage {
			word = "打回"
		}
		resp.Reason = fmt.Sprintf(
			"存在 clear/damage 分叉；裁决 %s 在 %d..%d 上选择%s，且当前所有相异分支均在其 seen 列表中，裁决有效",
			winner.ID, winner.Range.Lo, winner.Range.Hi, word)
	default:
		resp.Reason = "存在尚未裁决的分叉（相异分支未被任何有效裁决的 seen 覆盖），标记待复查"
		if winner != nil {
			resp.Reason = fmt.Sprintf(
				"裁决 %s 未覆盖后来出现的相异分支 %v（裁决只覆盖已经看到的分支），该件重新待复查",
				winner.ID, unseen)
		}
	}
	return resp
}
