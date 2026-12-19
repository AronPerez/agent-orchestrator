package agentaccount

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

var agyZeroRemainingPattern = regexp.MustCompile(`^0(?:\.0+)?%$`)

func (r agyPrintResponse) accountLimits(now time.Time) domain.AgentAccountLimits {
	data := r.Command.Data
	data.Groups = slices.Clone(data.Groups)
	for i, group := range data.Groups {
		data.Groups[i].Buckets = slices.Clone(group.Buckets)
		for j, bucket := range group.Buckets {
			if bucket.Disabled || bucket.RemainingFraction != nil || !agyExplicitZeroBucket(r.Command.Data, group.Name, bucket.Name, r.Response) {
				continue
			}
			zero := 0.0
			data.Groups[i].Buckets[j].RemainingFraction = &zero
		}
	}
	return data.limits(now)
}

func agyExplicitZeroBucket(data agyUsageData, groupName, bucketName, response string) bool {
	if groupName == "" || bucketName == "" {
		return false
	}
	buckets := 0
	for _, group := range data.Groups {
		if group.Name != groupName {
			continue
		}
		for _, bucket := range group.Buckets {
			if bucket.Name == bucketName {
				buckets++
			}
		}
	}
	if buckets != 1 {
		return false
	}
	rows, zero := 0, false
	for _, line := range strings.Split(response, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 3 || fields[0] != groupName || fields[1] != bucketName {
			continue
		}
		rows++
		zero = agyZeroRemainingPattern.MatchString(strings.TrimSpace(fields[2]))
	}
	return rows == 1 && zero
}
