package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// Server 仅用 net/http 标准库提供 JSON HTTP 服务。
type Server struct {
	store *Store
	mux   *http.ServeMux
}

func NewServer(store *Store) *Server {
	s := &Server{store: store, mux: http.NewServeMux()}
	s.routes()
	return s
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("POST /batches", s.handleCreateBatch)
	s.mux.HandleFunc("GET /batches", s.handleListBatches)
	s.mux.HandleFunc("POST /batches/{id}/scans", s.handleAddScan)
	s.mux.HandleFunc("POST /batches/{id}/decisions", s.handleAddDecision)
	s.mux.HandleFunc("GET /batches/{id}/summary", s.handleSummary)
	s.mux.HandleFunc("GET /batches/{id}/items/{item}", s.handleItem)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, apiError{Error: err.Error()})
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, errNotFound):
		return http.StatusNotFound
	case errors.Is(err, errConflict):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func (s *Server) handleCreateBatch(w http.ResponseWriter, r *http.Request) {
	var in CreateBatchInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	b, err := s.store.CreateBatch(in)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"accepted": true, "id": b.ID, "range": b.Range,
	})
}

func (s *Server) handleListBatches(w http.ResponseWriter, r *http.Request) {
	s.store.mu.RLock()
	ids := make([]string, 0, len(s.store.batches))
	for id := range s.store.batches {
		ids = append(ids, id)
	}
	s.store.mu.RUnlock()
	sort.Strings(ids)
	writeJSON(w, http.StatusOK, map[string]any{"batches": ids})
}

func (s *Server) handleAddScan(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("id")
	var in ObservationInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	obs, resend, err := s.store.AddObservation(batchID, in)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	note := ""
	if resend {
		note = "相同回执号与内容，按重发幂等处理"
	}
	writeJSON(w, http.StatusAccepted, acceptedResp{
		Accepted: true, ID: obs.ID, Resends: obs.resends, Note: note,
	})
}

func (s *Server) handleAddDecision(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("id")
	var in DecisionInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	d, resend, err := s.store.AddDecision(batchID, in)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	note := ""
	if resend {
		note = "相同裁决号与内容，按重发幂等处理"
	}
	writeJSON(w, http.StatusAccepted, acceptedResp{
		Accepted: true, ID: d.ID, Resends: d.resends, Note: note,
	})
}

func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("id")
	b, ok := s.store.GetBatch(batchID)
	if !ok {
		writeErr(w, http.StatusNotFound, errNotFound)
		return
	}
	var window *IntRange
	if q := r.URL.Query().Get("window"); q != "" {
		parts := strings.Split(q, "-")
		if len(parts) != 2 {
			writeErr(w, http.StatusBadRequest, errors.New("window 格式应为 lo-hi，例如 100-110"))
			return
		}
		lo, err1 := strconv.ParseInt(parts[0], 10, 64)
		hi, err2 := strconv.ParseInt(parts[1], 10, 64)
		if err1 != nil || err2 != nil {
			writeErr(w, http.StatusBadRequest, errors.New("window 边界必须是整数"))
			return
		}
		wr := IntRange{Lo: lo, Hi: hi}
		if err := validateRange(wr); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		window = &wr
	}

	// 锁内计算（汇总对证据集合是纯函数），并缓存整批汇总。
	s.store.mu.RLock()
	var sum Summary
	if window == nil && b.cachedSummary != nil {
		sum = *b.cachedSummary
	} else {
		sum = ComputeSummary(b, window)
		if window == nil {
			b.cachedSummary = &sum
		}
	}
	s.store.mu.RUnlock()
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleItem(w http.ResponseWriter, r *http.Request) {
	batchID := r.PathValue("id")
	x, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("件号必须是整数"))
		return
	}
	b, ok := s.store.GetBatch(batchID)
	if !ok {
		writeErr(w, http.StatusNotFound, errNotFound)
		return
	}
	s.store.mu.RLock()
	resp := EvidenceAt(b, x)
	s.store.mu.RUnlock()
	writeJSON(w, http.StatusOK, resp)
}
