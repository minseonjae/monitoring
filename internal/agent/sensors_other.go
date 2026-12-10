//go:build !linux && !darwin

package agent

import "monitoring/internal/proto"

// Windows has no standard API for CPU temperature.

type sensorPaths struct{}

func discoverSensors() sensorPaths { return sensorPaths{} }

func (sensorPaths) read() (*float64, []proto.Sensor, []proto.Fan) { return nil, nil, nil }

func (sensorPaths) power() *float64 { return nil }
