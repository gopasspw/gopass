package main

import (
	"strings"

	"github.com/blang/semver/v4"
)

func getVersion() semver.Version {
	sv, err := semver.Parse(strings.TrimPrefix(version, "v"))
	if err == nil {
		return sv
	}

	return semver.Version{
		Major: 1,
		Minor: 18,
		Patch: 3,
		Pre: []semver.PRVersion{
			{VersionStr: "git"},
		},
		Build: []string{"e1e64657"},
	}
}
