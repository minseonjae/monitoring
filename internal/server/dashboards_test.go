package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const hostA = "11111111-1111-1111-1111-111111111111"
const hostB = "22222222-2222-2222-2222-222222222222"

func TestDashboardsCRUD(t *testing.T) {
	srv, _, _ := newTestServer(t)

	rec := call(srv.handleCreateDashboard, "POST", "/api/dashboards", `{"name":"  서버  "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var d dashboard
	json.Unmarshal(rec.Body.Bytes(), &d)
	if d.Name != "서버" || d.ID == "" || d.Widgets == nil {
		t.Fatalf("created %+v", d)
	}

	widgets := fmt.Sprintf(`[
		{"id":"a1","type":"tile","metric":"cpu","size":2,"targets":[{"host":%q}]},
		{"id":"b2","type":"line","metric":"net_rx","range":"24h","size":6,"title":" 전체 수신 ","targets":[{"host":%q},{"host":%q}]},
		{"id":"c3","type":"line","metric":"blk_w","range":"live","size":3,"targets":[{"host":%q,"ctr":"db"}]}]`, hostA, hostA, hostB, hostA)
	rec = call(srv.handleUpdateDashboard, "PUT", "/", `{"name":"서버 2","widgets":`+widgets+`}`, "id", d.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	// Same body again: MariaDB would report 0 changed rows; still 200.
	if rec = call(srv.handleUpdateDashboard, "PUT", "/", `{"name":"서버 2","widgets":`+widgets+`}`, "id", d.ID); rec.Code != http.StatusOK {
		t.Fatalf("update again: %d %s", rec.Code, rec.Body)
	}

	rec = call(srv.handleListDashboards, "GET", "/api/dashboards", "")
	var list []dashboard
	json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0].Name != "서버 2" || len(list[0].Widgets) != 3 {
		t.Fatalf("list %+v", list)
	}
	if w := list[0].Widgets[1]; w.Title != "전체 수신" || len(w.Targets) != 2 || w.Range != "24h" {
		t.Errorf("widget %+v", w)
	}
	if w := list[0].Widgets[0]; w.Range != "" {
		t.Errorf("tile keeps a range: %+v", w)
	}

	for name, ws := range map[string]string{
		"tile with two targets": fmt.Sprintf(`[{"id":"a","type":"tile","metric":"cpu","size":2,"targets":[{"host":%q},{"host":%q}]}]`, hostA, hostB),
		"bad metric for host":   fmt.Sprintf(`[{"id":"a","type":"tile","metric":"blk_r","size":2,"targets":[{"host":%q}]}]`, hostA),
		"bad metric for ctr":    fmt.Sprintf(`[{"id":"a","type":"tile","metric":"temp","size":2,"targets":[{"host":%q,"ctr":"x"}]}]`, hostA),
		"mixed kinds":           fmt.Sprintf(`[{"id":"a","type":"line","metric":"cpu","range":"1h","size":3,"targets":[{"host":%q},{"host":%q,"ctr":"x"}]}]`, hostA, hostA),
		"bad range":             fmt.Sprintf(`[{"id":"a","type":"line","metric":"cpu","range":"2h","size":3,"targets":[{"host":%q}]}]`, hostA),
		"bad size":              fmt.Sprintf(`[{"id":"a","type":"tile","metric":"cpu","size":5,"targets":[{"host":%q}]}]`, hostA),
		"bad host id":           `[{"id":"a","type":"tile","metric":"cpu","size":2,"targets":[{"host":"../x"}]}]`,
		"duplicate ids":         fmt.Sprintf(`[{"id":"a","type":"tile","metric":"cpu","size":2,"targets":[{"host":%q}]},{"id":"a","type":"tile","metric":"mem","size":2,"targets":[{"host":%q}]}]`, hostA, hostA),
		"nine targets":          `[{"id":"a","type":"line","metric":"cpu","range":"live","size":6,"targets":[` + strings.TrimSuffix(strings.Repeat(fmt.Sprintf(`{"host":%q},`, hostA), 9), ",") + `]}]`,
		"unknown type":          fmt.Sprintf(`[{"id":"a","type":"pie","metric":"cpu","size":2,"targets":[{"host":%q}]}]`, hostA),
	} {
		if rec := call(srv.handleUpdateDashboard, "PUT", "/", `{"name":"x","widgets":`+ws+`}`, "id", d.ID); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := call(srv.handleUpdateDashboard, "PUT", "/", `{"name":"","widgets":[]}`, "id", d.ID); rec.Code != http.StatusBadRequest {
		t.Errorf("empty name: %d", rec.Code)
	}
	if rec := call(srv.handleUpdateDashboard, "PUT", "/", `{"name":"x","widgets":[]}`, "id", "00000000-0000-0000-0000-000000000000"); rec.Code != http.StatusNotFound {
		t.Errorf("update missing: %d", rec.Code)
	}

	if rec := call(srv.handleDeleteDashboard, "DELETE", "/", "", "id", d.ID); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := call(srv.handleDeleteDashboard, "DELETE", "/", "", "id", d.ID); rec.Code != http.StatusNotFound {
		t.Errorf("delete again: %d", rec.Code)
	}
}
