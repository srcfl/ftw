package config

import (
	"fmt"
	"slices"
)

// retiredDriverRepositoryFormat names the second driver format FTW read until
// v0.137.
const retiredDriverRepositoryFormat = "sourceful.driver-index/v1"

// dropRetiredDriverSources removes driver sources in that format, with one
// notice each. Validate refuses the format, and an old config.yaml or a
// restored backup that still lists one must not keep Core from starting.
func (c *Config) dropRetiredDriverSources() {
	repo := c.DeviceRepository
	if repo == nil || len(repo.Repositories) == 0 {
		return
	}
	repo.Repositories = slices.DeleteFunc(repo.Repositories, func(source DriverRepositorySource) bool {
		if source.Format != retiredDriverRepositoryFormat {
			return false
		}
		c.Retired = append(c.Retired, fmt.Sprintf(
			"device_repository %q is ignored: FTW no longer reads the driver format %s. FTW's own signed driver channel is unaffected.",
			source.ID, source.Format))
		return true
	})
	if len(repo.Repositories) == 0 {
		// The same default a site with no listed source gets.
		repo.Repositories = []DriverRepositorySource{defaultDriverRepository()}
	}
}
