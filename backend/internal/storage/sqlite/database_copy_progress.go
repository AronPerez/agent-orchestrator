package sqlite

import "context"

// UpdateCopyProgress describes the database copy made before an update.
type UpdateCopyProgress struct {
	Method   string // "clone" or "copy"; "" on the first report, before the method is known
	Done     int64  // pages copied; 0 for a clone
	Total    int64  // pages in the source; 0 when unknown
	Finished bool
}

type updateCopyProgressKey struct{}

// withUpdateCopyProgress sends the progress of copies made under ctx to report.
func withUpdateCopyProgress(ctx context.Context, report func(UpdateCopyProgress)) context.Context {
	if report == nil {
		return ctx
	}
	return context.WithValue(ctx, updateCopyProgressKey{}, report)
}

func reportUpdateCopy(ctx context.Context, p UpdateCopyProgress) {
	if report, ok := ctx.Value(updateCopyProgressKey{}).(func(UpdateCopyProgress)); ok {
		report(p)
	}
}
