package opencode

import "io"

func (b *boundedBuffer) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, r)
}

func (b *boundedBuffer) commandError(err error) error {
	if b.outputErr != nil {
		return b.outputErr
	}
	return err
}
