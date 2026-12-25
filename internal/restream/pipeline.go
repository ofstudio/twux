package restream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ofstudio/twux/pkg/noplog"
)

const (
	// ReasonSourceEnded indicates the source stream ended normally (streamlink exit 0).
	ReasonSourceEnded = "source_ended"
	// ReasonStopped indicates the run was stopped by cancellation of the context.
	ReasonStopped = "stopped"
	// ReasonFailed indicates the pipeline failed and retries were exhausted.
	ReasonFailed = "failed"
)

// Params configures one restream run.
type Params struct {
	SourceURL     string        // full source URL (e.g. https://www.twitch.tv/channel)
	Quality       string        // streamlink quality selector (default: best)
	RTMPServer    string        // destination RTMP server URL
	RTMPKey       string        // destination stream key
	StreamlinkBin string        // streamlink binary name or path (default: streamlink)
	FFmpegBin     string        // ffmpeg binary name or path (default: ffmpeg)
	MaxRetries    int           // max retries after a failed attempt (0 = no retries)
	BackoffMin    time.Duration // initial backoff between attempts
	BackoffMax    time.Duration // maximum backoff between attempts
}

// Result describes why a restream run finished.
type Result struct {
	Reason string
	Err    error
}

// Supervisor runs the streamlink -> ffmpeg pipeline with supervision and retries.
type Supervisor struct {
	log *slog.Logger
}

// New creates a new Supervisor.
func New() *Supervisor {
	return &Supervisor{log: noplog.Logger()}
}

// WithLogger sets the logger.
func (s *Supervisor) WithLogger(log *slog.Logger) *Supervisor {
	s.log = log
	return s
}

// Run starts the pipeline and supervises it until ctx is canceled,
// the source ends normally, or retries are exhausted.
// onLine, if non-nil, receives output lines of streamlink and ffmpeg.
func (s *Supervisor) Run(ctx context.Context, p Params, onLine func(string)) Result {
	p = p.withDefaults()

	var lastErr error
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return Result{Reason: ReasonStopped}
		}

		err := s.attempt(ctx, p, onLine)
		if ctx.Err() != nil {
			return Result{Reason: ReasonStopped}
		}
		if err == nil {
			return Result{Reason: ReasonSourceEnded}
		}
		lastErr = err
		s.log.WarnContext(ctx, "[restream] pipeline failed", "attempt", attempt+1, "error", lastErr)

		if attempt >= p.MaxRetries {
			return Result{Reason: ReasonFailed, Err: fmt.Errorf("restream failed after %d attempts: %w", attempt+1, lastErr)}
		}

		backoff := p.backoff(attempt)
		s.log.InfoContext(ctx, "[restream] retrying", "next_attempt", attempt+2, "backoff", backoff.String())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{Reason: ReasonStopped}
		case <-timer.C:
		}
	}
}

// attempt runs a single pipeline attempt. It returns nil only when the source
// stream ended normally; otherwise it returns the failure cause (or ctx error on stop).
func (s *Supervisor) attempt(ctx context.Context, p Params, onLine func(string)) error {
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("failed to create pipe: %w", err)
	}

	rtmpURL := strings.TrimRight(p.RTMPServer, "/") + "/" + p.RTMPKey

	// Use exec.Command without CommandContext: cleanup is handled explicitly
	// by process groups so children never leak.
	sl := exec.Command(p.StreamlinkBin, "-O", p.SourceURL, p.Quality)
	ff := exec.Command(p.FFmpegBin,
		"-fflags", "+igndts",
		"-hide_banner",
		"-nostats",
		"-i", "pipe:0",
		"-flags:v", "+global_header",
		"-bsf:v", "dump_extra",
		"-bsf:a", "aac_adtstoasc",
		"-c:v", "copy",
		"-c:a", "aac",
		"-bufsize", "2000k",
		"-f", "flv",
		rtmpURL,
	)
	sl.Stdout = pipeW
	ff.Stdin = pipeR
	// Mask the RTMP stream key in process output so logs never expose it.
	maskLine := func(line string) string {
		if p.RTMPKey != "" {
			return strings.ReplaceAll(line, p.RTMPKey, "***")
		}
		return line
	}

	slW := &lineWriter{source: "streamlink", onLine: onLine, mask: maskLine}
	ffW := &lineWriter{source: "ffmpeg", onLine: onLine, mask: maskLine}
	sl.Stderr = slW
	ff.Stderr = ffW
	sl.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ff.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err = ff.Start(); err != nil {
		_ = pipeR.Close()
		_ = pipeW.Close()
		return fmt.Errorf("failed to start ffmpeg: %w", err)
	}
	if err = sl.Start(); err != nil {
		_ = pipeR.Close()
		_ = pipeW.Close()
		_ = syscall.Kill(-ff.Process.Pid, syscall.SIGKILL)
		_ = ff.Wait()
		return fmt.Errorf("failed to start streamlink: %w", err)
	}
	// Close parent copies so EOF is delivered when the child closes its end.
	_ = pipeW.Close()
	_ = pipeR.Close()

	s.log.InfoContext(ctx, "[restream] pipeline started",
		"source", p.SourceURL, "quality", p.Quality, "server", p.RTMPServer,
		"sl_pid", sl.Process.Pid, "ff_pid", ff.Process.Pid)

	slDone := make(chan error, 1)
	ffDone := make(chan error, 1)
	go func() { slDone <- sl.Wait() }()
	go func() { ffDone <- ff.Wait() }()

	var slErr, ffErr error
	var slExited, ffExited bool

	// killAll terminates both process groups and reaps both processes.
	killAll := func() {
		for _, pid := range []int{sl.Process.Pid, ff.Process.Pid} {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		}
		_ = pipeW.Close()
		_ = pipeR.Close()

		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for !slExited || !ffExited {
			select {
			case slErr = <-slDone:
				slExited = true
			case ffErr = <-ffDone:
				ffExited = true
			case <-timer.C:
				for _, pid := range []int{sl.Process.Pid, ff.Process.Pid} {
					_ = syscall.Kill(-pid, syscall.SIGKILL)
				}
				if !slExited {
					slErr = <-slDone
					slExited = true
				}
				if !ffExited {
					ffErr = <-ffDone
					ffExited = true
				}
			}
		}
	}

	for !slExited || !ffExited {
		select {
		case <-ctx.Done():
			s.log.InfoContext(ctx, "[restream] stopping pipeline")
			killAll()
			return ctx.Err()

		case slErr = <-slDone:
			slExited = true
			if slErr == nil {
				// Source ended normally: give ffmpeg time to flush to RTMP.
				select {
				case ffErr = <-ffDone:
					ffExited = true
					if ffErr != nil {
						return fmt.Errorf("ffmpeg failed after source end: %w", ffErr)
					}
					return nil
				case <-time.After(30 * time.Second):
					killAll()
					return errors.New("ffmpeg did not finish within 30s after source ended")
				case <-ctx.Done():
					killAll()
					return ctx.Err()
				}
			}
			killAll()
			return fmt.Errorf("streamlink exited: %w", slErr)

		case ffErr = <-ffDone:
			ffExited = true
			if !slExited {
				// ffmpeg died first: stop streamlink and fail the attempt.
				killAll()
				if ffErr != nil {
					return fmt.Errorf("ffmpeg exited: %w", ffErr)
				}
				return errors.New("ffmpeg exited unexpectedly")
			}
			// Both processes finished.
			if ffErr != nil {
				return fmt.Errorf("ffmpeg exited: %w", ffErr)
			}
			if slErr != nil {
				return fmt.Errorf("streamlink exited: %w", slErr)
			}
			return nil
		}
	}
	return nil
}

func (p Params) withDefaults() Params {
	if p.Quality == "" {
		p.Quality = "best"
	}
	if p.StreamlinkBin == "" {
		p.StreamlinkBin = "streamlink"
	}
	if p.FFmpegBin == "" {
		p.FFmpegBin = "ffmpeg"
	}
	if p.BackoffMin <= 0 {
		p.BackoffMin = 5 * time.Second
	}
	if p.BackoffMax <= 0 {
		p.BackoffMax = 60 * time.Second
	}
	return p
}

func (p Params) backoff(attempt int) time.Duration {
	d := p.BackoffMin << attempt
	if d > p.BackoffMax || d <= 0 {
		return p.BackoffMax
	}
	return d
}

// lineWriter buffers partial writes and emits complete lines on '\n' or '\r'.
type lineWriter struct {
	mu     sync.Mutex
	source string
	buf    string
	mask   func(string) string
	onLine func(string)
}

func (w *lineWriter) Write(b []byte) (int, error) {
	if w.onLine == nil {
		return len(b), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf += string(b)
	for {
		i := strings.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		line := strings.TrimSpace(w.buf[:i])
		w.buf = w.buf[i+1:]
		if line != "" {
			if w.mask != nil {
				line = w.mask(line)
			}
			w.onLine(w.source + ": " + line)
		}
	}
	return len(b), nil
}
