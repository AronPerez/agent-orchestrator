package automation

import "github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"

// runLimit validates a requested run limit. 0 means none.
func runLimit(requested *int64, called bool) (*int64, error) {
	if requested == nil || *requested == 0 {
		return nil, nil
	}
	if *requested < 0 {
		return nil, apierr.Invalid("INVALID_AUTOMATION_SCHEDULE", "runsLeft cannot be negative", nil)
	}
	if called {
		return nil, apierr.Invalid("INVALID_AUTOMATION_SCHEDULE", "An automation that runs when called has no schedule", nil)
	}
	limit := *requested
	return &limit, nil
}

// Preview lists what a schedule would do if it were saved now.
func (s *Service) Preview(input ScheduleInput, runsLeft *int64) (Preview, error) {
	if _, err := runLimit(runsLeft, false); err != nil {
		return Preview{}, err
	}
	preview, err := PreviewSchedule(input, s.clock().UTC(), runsLeft)
	if err != nil {
		return Preview{}, apierr.Invalid("INVALID_AUTOMATION_SCHEDULE", err.Error(), nil)
	}
	return preview, nil
}
