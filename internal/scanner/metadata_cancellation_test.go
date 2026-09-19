package scanner

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

type blockingMetadataSource struct {
	readStarted chan struct{}
	closed      chan struct{}
	startOnce   sync.Once
	closeOnce   sync.Once
}

func newBlockingMetadataSource() *blockingMetadataSource {
	return &blockingMetadataSource{
		readStarted: make(chan struct{}),
		closed:      make(chan struct{}),
	}
}

func (source *blockingMetadataSource) Read([]byte) (int, error) {
	source.startOnce.Do(func() { close(source.readStarted) })
	<-source.closed
	return 0, io.ErrClosedPipe
}

func (source *blockingMetadataSource) Seek(int64, int) (int64, error) {
	return 0, nil
}

func (source *blockingMetadataSource) Close() error {
	source.closeOnce.Do(func() { close(source.closed) })
	return nil
}

func TestMetadataReadCancellationClosesBlockingSource(t *testing.T) {
	source := newBlockingMetadataSource()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := readMetadataContext(ctx, source)
		result <- err
	}()

	select {
	case <-source.readStarted:
	case <-time.After(time.Second):
		t.Fatal("metadata parser did not enter the blocking read")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("metadata read error = %v, want context cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("metadata read did not unblock after cancellation")
	}
}
