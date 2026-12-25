package restream

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeScript(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+content), 0o755))
	return path
}

func TestSourceEndsNormally(t *testing.T) {
	// streamlink emits a couple of bytes and exits 0 -> source ended.
	sl := writeScript(t, "streamlink", "echo stream-data\necho 'sl info' >&2\nexit 0\n")
	// ffmpeg reads stdin to EOF and exits 0.
	ff := writeScript(t, "ffmpeg", "cat >/dev/null\necho 'ff done' >&2\nexit 0\n")

	var mu sync.Mutex
	var lines []string

	sup := New()
	res := sup.Run(context.Background(), Params{
		SourceURL:     "https://www.twitch.tv/test",
		RTMPServer:    "rtmp://127.0.0.1:1935/live",
		RTMPKey:       "key",
		StreamlinkBin: sl,
		FFmpegBin:     ff,
	}, func(line string) {
		mu.Lock()
		lines = append(lines, line)
		mu.Unlock()
	})

	require.Equal(t, ReasonSourceEnded, res.Reason)
	require.NoError(t, res.Err)
	mu.Lock()
	require.NotEmpty(t, lines)
	mu.Unlock()
}

func TestSourceExitsAfterEOF(t *testing.T) {
	for _, tc := range []struct {
		code int
		want string
	}{{0, ReasonSourceEnded}, {1, ReasonFailed}} {
		t.Run(tc.want, func(t *testing.T) {
			sl := writeScript(t, "streamlink", fmt.Sprintf("echo data\nexec 1>&-\nsleep 0.1\nexit %d\n", tc.code))
			ff := writeScript(t, "ffmpeg", "cat >/dev/null\n")
			res := New().Run(t.Context(), Params{StreamlinkBin: sl, FFmpegBin: ff}, nil)
			require.Equal(t, tc.want, res.Reason)
			if tc.code != 0 {
				require.ErrorContains(t, res.Err, "streamlink exited")
			}
		})
	}
}

func TestRetriesExhaustedOnOffline(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "counter")
	sl := writeScript(t, "streamlink", fmt.Sprintf("echo 1 >> %s\necho 'twitch: channel is offline' >&2\nexit 1\n", counter))
	ff := writeScript(t, "ffmpeg", "cat >/dev/null >/dev/null 2>&1\nexit 0\n")

	sup := New()
	res := sup.Run(context.Background(), Params{
		SourceURL:     "https://www.twitch.tv/offline",
		RTMPServer:    "rtmp://127.0.0.1:1935/live",
		RTMPKey:       "key",
		StreamlinkBin: sl,
		FFmpegBin:     ff,
		MaxRetries:    2, // 3 attempts total
		BackoffMin:    20 * time.Millisecond,
		BackoffMax:    50 * time.Millisecond,
	}, nil)

	require.Equal(t, ReasonFailed, res.Reason)
	require.Error(t, res.Err)
	data, err := os.ReadFile(counter)
	require.NoError(t, err)
	require.Equal(t, 3, strings.Count(string(data), "\n")) // 3 attempts
}

func TestStopCancelsRunningPipeline(t *testing.T) {
	sl := writeScript(t, "streamlink", "printf 'data'\nsleep 30\nexit 0\n")
	ff := writeScript(t, "ffmpeg", "cat >/dev/null\nexit 0\n")

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	sup := New()
	res := sup.Run(ctx, Params{
		SourceURL:     "https://www.twitch.tv/test",
		RTMPServer:    "rtmp://127.0.0.1:1935/live",
		RTMPKey:       "key",
		StreamlinkBin: sl,
		FFmpegBin:     ff,
		MaxRetries:    5,
	}, nil)
	elapsed := time.Since(start)

	require.Equal(t, ReasonStopped, res.Reason)
	require.Less(t, elapsed, 10*time.Second)
}
