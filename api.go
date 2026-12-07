package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"time"
)

// NewRouter 注册全部 /api 路由并返回 ServeMux。静态前端由 main.go 挂在同一 mux 的 "/" 上。
func NewRouter(store *Store) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, store.Snapshot())
	})

	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit == 0 {
			limit = 200
		}
		if limit > 1000 {
			limit = 1000
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": store.Events(limit)})
	})

	// 老人
	mux.HandleFunc("POST /api/elders", func(w http.ResponseWriter, r *http.Request) {
		var in RegisterElderInput
		if !decodeBody(w, r, &in) {
			return
		}
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return registerElder(st, now, in)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/elders/{id}/yield", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Note string `json:"note"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return YieldPosition(st, now, id, body.Note)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/elders/{id}/reapply", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return ReapplyElder(st, now, id)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/elders/{id}/decease", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		res, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return MarkElderDeceased(st, now, id)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res, "state": snap})
	})

	// 床位
	mux.HandleFunc("POST /api/beds", func(w http.ResponseWriter, r *http.Request) {
		var in RegisterBedInput
		if !decodeBody(w, r, &in) {
			return
		}
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return registerBed(st, now, in)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/beds/{id}/vacate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return VacateBed(st, now, id, body.Reason)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/beds/{id}/match", func(w http.ResponseWriter, r *http.Request) {
		report, err := store.Match(r.PathValue("id"))
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, report)
	})

	mux.HandleFunc("POST /api/beds/{id}/allocate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ElderID       string `json:"elder_id"`
			CareRelax     int    `json:"care_relax"`
			MinTenureDays int    `json:"min_tenure_days"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			b, e, err := AllocateBed(st, now, id, body.ElderID, body.CareRelax, body.MinTenureDays)
			if err != nil {
				return nil, err
			}
			return map[string]any{"bed": b, "elder": e}, nil
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	// 策略
	mux.HandleFunc("PUT /api/policy", func(w http.ResponseWriter, r *http.Request) {
		var p Policy
		if !decodeBody(w, r, &p) {
			return
		}
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return UpdatePolicy(st, now, p)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	// 让位链
	mux.HandleFunc("POST /api/chains", func(w http.ResponseWriter, r *http.Request) {
		var in CreateChainInput
		if !decodeBody(w, r, &in) {
			return
		}
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return CreateChain(st, now, in)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/chains/{id}/links", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RecipientID string `json:"recipient_id"`
			Relation    string `json:"relation"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			return AddChainLink(st, now, id, body.RecipientID, body.Relation)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	mux.HandleFunc("POST /api/chains/{id}/death", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ElderID string `json:"elder_id"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		id := r.PathValue("id")
		// 病故处理走统一入口（会处理该老人所在的全部活跃链）；路径中的 chain id 用于前端定位。
		res, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			if ch := findChain(st, id); ch == nil {
				return nil, ErrNotFound
			}
			return MarkElderDeceased(st, now, body.ElderID)
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res, "state": snap})
	})

	mux.HandleFunc("POST /api/chains/{id}/allocate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			BedID string `json:"bed_id"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		id := r.PathValue("id")
		_, snap, err := store.mutate(func(st *State, now time.Time) (any, error) {
			ch, b, e, err := AllocateViaChain(st, now, id, body.BedID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"chain": ch, "bed": b, "elder": e}, nil
		})
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	// 运维/演示
	mux.HandleFunc("POST /api/admin/reset", func(w http.ResponseWriter, r *http.Request) {
		snap, err := store.Reset()
		if err != nil {
			writeBizError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": snap})
	})

	// 前端静态资源（web/ 通过 go:embed 内嵌，单二进制即可部署）。
	webSub, err := fs.Sub(webEmbed, "web")
	if err != nil {
		log.Fatalf("加载前端资源失败: %v", err)
	}
	mux.Handle("GET /", http.FileServer(http.FS(webSub)))

	return mux
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求体不是合法 JSON：" + err.Error()})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeBizError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, ErrConflict):
		code = http.StatusConflict
	}
	log.Printf("api error: %v", err)
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

// statusRecorder 记录响应状态码用于访问日志。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("%s %s -> %d", r.Method, r.URL.RequestURI(), rec.status)
	})
}
