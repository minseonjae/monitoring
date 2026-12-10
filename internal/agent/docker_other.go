//go:build windows

package agent

import "monitoring/internal/proto"

// Docker Desktop on Windows talks over a named pipe; not supported yet.
type dockerCollector struct{}

func newDockerCollector(uint64) *dockerCollector { return &dockerCollector{} }

func (*dockerCollector) available() bool { return false }

func (*dockerCollector) sample(float64) ([]proto.Container, string) { return nil, "" }
