package main

import (
	"io"
	"time"

	"github.com/Microsoft/go-winio"
)

func acceptDesktopLogPipe(name string) (io.ReadCloser, error) {
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;OW)",
		InputBufferSize:    32 << 10,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = listener.Close() }()
	timeout := time.AfterFunc(5*time.Second, func() { _ = listener.Close() })
	defer timeout.Stop()
	return listener.Accept()
}
