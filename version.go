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
		Minor: 17,
		Patch: 7,
		Pre: []semver.PRVersion{
			{VersionStr: "git"},
		},
		Build: []string{"4a0e93f3"},
	}
}
