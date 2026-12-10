package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"monitoring/internal/proto"
)

// Containers are collected only after Docker is added for the host.
func TestDockerToggle(t *testing.T) {
	ctx := context.Background()
	db, err := OpenStore(ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "d.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.migrate(ctx); err != nil { // second run: the column already exists
		t.Fatal(err)
	}
	id := "11111111-1111-1111-1111-111111111111"
	if _, err := db.ExecContext(ctx, "INSERT INTO hosts (id, name, secret_hash, created_at) VALUES (?, 'h', ?, 0)", id, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	push := func() *proto.Sample {
		now := time.Now()
		p := &proto.Push{Static: &proto.Static{Docker: true}, Samples: []proto.Sample{{TS: now.UnixMilli(),
			Containers: []proto.Container{{Name: "web", State: "running"}}}}}
		st.Ingest(id, p, now)
		d, _ := st.Detail(id, now)
		return d.Sample
	}
	if s := push(); len(s.Containers) != 0 || st.DockerOn(id) {
		t.Fatalf("containers kept before Docker was added: %+v", s.Containers)
	}
	if len(st.Docker(time.Now())) != 0 {
		t.Fatal("host listed on the Docker page before it was added")
	}
	st.setDocker(id, true)
	if s := push(); len(s.Containers) != 1 || len(st.Docker(time.Now())) != 1 {
		t.Fatalf("containers missing after Docker was added")
	}
	st.setDocker(id, false)
	if d, _ := st.Detail(id, time.Now()); len(d.Sample.Containers) != 0 {
		t.Fatal("live list not cleared when Docker was removed")
	}
	// Persisted flag survives a reload.
	if _, err := db.ExecContext(ctx, "UPDATE hosts SET docker_on=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	st2, _ := LoadState(ctx, db)
	if !st2.DockerOn(id) {
		t.Fatal("docker_on not loaded")
	}
}
