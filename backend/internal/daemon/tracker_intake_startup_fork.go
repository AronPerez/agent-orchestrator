package daemon

import "context"

func trackerIntakeStartupCheck(sessions any) func(context.Context) error {
	if startup, ok := sessions.(interface{ PrepareTrackerIntake(context.Context) error }); ok {
		return startup.PrepareTrackerIntake
	}
	return nil
}
