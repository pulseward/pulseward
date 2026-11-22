package errors

import "context"

func (m *Module) runRetention(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
