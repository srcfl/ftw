//go:build !linux

package driverlab

import "errors"

const workerSupported = false

func boundWorkerMemory() error {
	return errors.New("driver replay requires Linux resource limits")
}
