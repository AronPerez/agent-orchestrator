package controllers

import (
	"testing"
	"time"
)

func SetArtifactTempWritten(fn func()) func() {
	previous := artifactTempWritten
	artifactTempWritten = fn
	return func() { artifactTempWritten = previous }
}

func SetProjectOverlapStreamPollIntervalForTest(t *testing.T, interval time.Duration) {
	previous := projectOverlapStreamPollInterval
	projectOverlapStreamPollInterval = interval
	t.Cleanup(func() { projectOverlapStreamPollInterval = previous })
}
