package upstream

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestImagePollInitialWaitCancellation(t *testing.T) {
	client := &OpenAIBackendAPI{options: OpenAIBackendOptions{ImagePollInitialWait: 10}}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	start := time.Now()
	if _, err := client.PollImages(ctx, "test"); !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Fatal(err)
	}
	if _, err := client.PollImagesFor(context.Background(), "test", 0); !errors.Is(err, ErrImagePollTimeout) {
		t.Fatal(err)
	}
}
