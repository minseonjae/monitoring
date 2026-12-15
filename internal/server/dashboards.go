package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Custom dashboards: named pages of widgets the user lays out. There is one
// account today, so every dashboard is shared (owner_id stays NULL); the
// column is there for per-account dashboards later.
//
// A widget only says what to show; the browser fetches the data from the
// usual live stream, /recent and /history.

const (
	maxDashboards    = 50
	maxWidgets       = 48
	maxTargets       = 8 // series one chart can tell apart (the palette has 8 colours)
	maxDashboardBody = 256 << 10
)

// Metrics a widget may plot, by target kind.
var (
	hostMetrics = map[string]bool{"cpu": true, "mem": true, "temp": true, "power": true,
		"net_rx": true, "net_tx": true, "disk_r": true, "disk_w": true}
	ctrMetrics = map[string]bool{"cpu": true, "mem": true, "net_rx": true, "net_tx": true, "blk_r": true, "blk_w": true}
	widgetSize = map[int]bool{2: true, 3: true, 4: true, 6: true} // columns of a 6-column grid
	widgetID   = regexp.MustCompile(`^[a-z0-9]{1,16}$`)
	hostIDRe   = regexp.MustCompile(`^[0-9a-f-]{36}$`)
)

type dashTarget struct {
	Host string `json:"host"`
	Ctr  string `json:"ctr,omitempty"` // container name; empty = the host itself
}

type dashWidget struct {
	ID      string       `json:"id"`
	Type    string       `json:"type"` // "tile" (current value) or "line" (chart)
	Title   string       `json:"title,omitempty"`
	Metric  string       `json:"metric"`
	Range   string       `json:"range,omitempty"` // line only: "live" or a history range
	Size    int          `json:"size"`
	Targets []dashTarget `json:"targets"`
}

type dashboard struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Widgets []dashWidget `json:"widgets"`
}

func validDashName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return "", errors.New("대시보드 이름은 1~64자여야 합니다")
	}
	return name, nil
}

func validateWidgets(ws []dashWidget) error {
	if len(ws) > maxWidgets {
		return errors.New("위젯은 대시보드마다 최대 48개입니다")
	}
	seen := map[string]bool{}
	for i := range ws {
		w := &ws[i]
		if !widgetID.MatchString(w.ID) || seen[w.ID] {
			return errors.New("위젯 ID가 올바르지 않습니다")
		}
		seen[w.ID] = true
		w.Title = strings.TrimSpace(w.Title)
		if utf8.RuneCountInString(w.Title) > 64 {
			return errors.New("위젯 제목은 64자까지입니다")
		}
		if !widgetSize[w.Size] {
			return errors.New("위젯 크기가 올바르지 않습니다")
		}
		switch w.Type {
		case "tile":
			if len(w.Targets) != 1 {
				return errors.New("숫자 위젯은 대상이 하나여야 합니다")
			}
			w.Range = ""
		case "line":
			if len(w.Targets) < 1 || len(w.Targets) > maxTargets {
				return errors.New("그래프 위젯의 대상은 1~8개입니다")
			}
			if _, ok := historyRanges[w.Range]; !ok && w.Range != "live" {
				return errors.New("그래프 기간이 올바르지 않습니다")
			}
		default:
			return errors.New("위젯 종류가 올바르지 않습니다")
		}
		ctr := w.Targets[0].Ctr != ""
		for _, t := range w.Targets {
			if !hostIDRe.MatchString(t.Host) || utf8.RuneCountInString(t.Ctr) > 128 {
				return errors.New("위젯 대상이 올바르지 않습니다")
			}
			if (t.Ctr != "") != ctr {
				return errors.New("한 위젯에 호스트와 컨테이너를 섞을 수 없습니다")
			}
		}
		if ctr && !ctrMetrics[w.Metric] || !ctr && !hostMetrics[w.Metric] {
			return errors.New("이 대상에 쓸 수 없는 지표입니다")
		}
	}
	return nil
}

func (s *Server) handleListDashboards(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.QueryContext(r.Context(), "SELECT id, name, widgets FROM dashboards ORDER BY position, updated_at")
	if err != nil {
		s.internalError(w, "dashboards", err)
		return
	}
	defer rows.Close()
	out := []dashboard{}
	for rows.Next() {
		var d dashboard
		var ws string
		if err := rows.Scan(&d.ID, &d.Name, &ws); err != nil {
			s.internalError(w, "dashboards scan", err)
			return
		}
		if json.Unmarshal([]byte(ws), &d.Widgets) != nil || d.Widgets == nil {
			d.Widgets = []dashWidget{}
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		s.internalError(w, "dashboards rows", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateDashboard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(w, r, maxSmallBytes, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name, err := validDashName(req.Name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	var n, pos int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(position), 0) FROM dashboards").Scan(&n, &pos); err != nil {
		s.internalError(w, "dashboards count", err)
		return
	}
	if n >= maxDashboards {
		writeErr(w, http.StatusConflict, "대시보드는 최대 50개입니다")
		return
	}
	d := dashboard{ID: newUUID(), Name: name, Widgets: []dashWidget{}}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO dashboards (id, name, widgets, position, updated_at) VALUES (?, ?, '[]', ?, ?)",
		d.ID, d.Name, pos+1, time.Now().Unix()); err != nil {
		s.internalError(w, "dashboard create", err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) handleUpdateDashboard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string       `json:"name"`
		Widgets []dashWidget `json:"widgets"`
	}
	if err := decodeJSON(w, r, maxDashboardBody, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name, err := validDashName(req.Name)
	if err == nil {
		if req.Widgets == nil {
			req.Widgets = []dashWidget{}
		}
		err = validateWidgets(req.Widgets)
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ws, _ := json.Marshal(req.Widgets)
	res, err := s.db.ExecContext(r.Context(), "UPDATE dashboards SET name=?, widgets=?, updated_at=? WHERE id=?",
		name, string(ws), time.Now().Unix(), r.PathValue("id"))
	if err != nil {
		s.internalError(w, "dashboard update", err)
		return
	}
	if !s.dashboardExists(w, r, res) {
		return
	}
	writeJSON(w, http.StatusOK, dashboard{ID: r.PathValue("id"), Name: name, Widgets: req.Widgets})
}

func (s *Server) handleDeleteDashboard(w http.ResponseWriter, r *http.Request) {
	res, err := s.db.ExecContext(r.Context(), "DELETE FROM dashboards WHERE id=?", r.PathValue("id"))
	if err != nil {
		s.internalError(w, "dashboard delete", err)
		return
	}
	if !s.dashboardExists(w, r, res) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// dashboardExists answers 404 when a statement touched no row. MariaDB
// counts an UPDATE that changes nothing as 0 rows, so that case asks again.
func (s *Server) dashboardExists(w http.ResponseWriter, r *http.Request, res sql.Result) bool {
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return true
	}
	var one int
	err := s.db.QueryRowContext(r.Context(), "SELECT 1 FROM dashboards WHERE id=?", r.PathValue("id")).Scan(&one)
	if err == nil && r.Method != http.MethodDelete {
		return true
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.internalError(w, "dashboard lookup", err)
		return false
	}
	writeErr(w, http.StatusNotFound, "대시보드가 없습니다")
	return false
}
