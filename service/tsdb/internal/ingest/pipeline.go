package ingest

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"true-pms-online/service/tsdb/internal/config"
	"true-pms-online/service/tsdb/internal/jsonw"
)

// ErrBodyTooLarge: more than TSDB_MAX_BODY bytes after decompression.
var ErrBodyTooLarge = errors.New("body too large")

// BodyError: the body could not be read or decompressed (bad gzip, client went away).
type BodyError struct{ Err error }

func (e *BodyError) Error() string { return e.Err.Error() }
func (e *BodyError) Unwrap() error { return e.Err }

// StorageError: a batch could not be written.
type StorageError struct{ Err error }

func (e *StorageError) Error() string { return e.Err.Error() }
func (e *StorageError) Unwrap() error { return e.Err }

// LineFailure is one rejected line in the response.
type LineFailure struct {
	Line  int
	Error string
	Text  string
}

// Result counts what happened; it is filled in place so the caller has the counts on error too.
type Result struct {
	Success int64 // points written to storage
	Failed  int64 // lines rejected
	Errors  []LineFailure
}

type limitedReader struct {
	r     io.Reader
	n     int64
	limit int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n += int64(n)
	if l.n > l.limit {
		return 0, ErrBodyTooLarge
	}
	return n, err
}

// openBody passes plain bytes through and decompresses gzip (detected by its magic bytes, so the
// Content-Encoding header does not matter; concatenated .gz members are read one after another).
func openBody(body io.Reader) (io.Reader, error) {
	br := bufio.NewReaderSize(body, 1<<20)
	head, _ := br.Peek(2)
	if len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, &BodyError{fmt.Errorf("invalid gzip body: %w", err)}
		}
		return gz, nil
	}
	return br, nil
}

type job struct {
	cols   *Columns
	series map[uint64]NewSeries
}

// Run parses every line of body and stores the points. Parsing runs ahead of storage by one batch:
// while one batch is being inserted, the next is parsed. Run returns only after every insert has
// finished, so the counts in res are exactly what was stored.
func Run(ctx context.Context, body io.Reader, w Writer, s *config.Settings, cache *SeriesCache, res *Result) error {
	now := time.Now().UnixMilli()
	minMs := now - int64(s.MaxRetentionDays)*DayMs
	maxMs := now + int64(s.FutureToleranceS)*1000
	parser := NewParser(minMs, maxMs, s.MaxTags)

	src, err := openBody(body)
	if err != nil {
		return err
	}
	lr := &limitedReader{r: src, limit: s.MaxBody}
	rd := bufio.NewReaderSize(lr, 1<<20)

	// One batch being parsed, one being written: two column sets alternate.
	spare := make(chan *Columns, 2)
	spare <- newColumns(s.BatchRows)
	batch := NewBatch(cache, s.BatchRows)

	jobs := make(chan job)
	var flushErr error
	failed := make(chan struct{}) // closed on the first write error; later batches are dropped
	done := make(chan struct{})
	go func() {
		defer close(done)
		for j := range jobs {
			if flushErr == nil {
				if err := w.Write(ctx, j.series, j.cols); err != nil {
					flushErr = err
					close(failed)
				} else {
					cache.AddAll(j.series)
					res.Success += int64(j.cols.Len())
				}
			}
			spare <- j.cols
		}
	}()
	failedFlush := func() bool {
		select {
		case <-failed:
			return true
		default:
			return false
		}
	}
	finish := func() error {
		close(jobs)
		<-done
		if flushErr != nil {
			return &StorageError{flushErr}
		}
		return nil
	}
	handOff := func() bool {
		cols, series := batch.take(<-spare)
		select {
		case jobs <- job{cols, series}:
			return true
		case <-failed: // writer stopped after an error
			spare <- cols
			return false
		}
	}

	fail := func(lineno int, msg string, text []byte) {
		res.Failed++
		if len(res.Errors) < s.MaxErrors {
			res.Errors = append(res.Errors, LineFailure{lineno, msg, jsonw.Truncate(jsonw.ValidUTF8(text), 200)})
		}
	}

	var long []byte
	lineno := 0
	for {
		line, rerr := rd.ReadSlice('\n')
		if rerr == bufio.ErrBufferFull { // a line longer than the buffer: collect it
			long = append(long[:0], line...)
			for rerr == bufio.ErrBufferFull {
				line, rerr = rd.ReadSlice('\n')
				long = append(long, line...)
			}
			line = long
		}
		if rerr != nil && rerr != io.EOF {
			ferr := finish()
			if errors.Is(rerr, ErrBodyTooLarge) {
				if ferr != nil {
					return ferr
				}
				return ErrBodyTooLarge
			}
			if ferr != nil {
				return ferr
			}
			return &BodyError{rerr}
		}
		if len(line) > 0 {
			lineno++
			t := TrimSpace(line)
			if len(t) > 0 && t[0] != '#' {
				metric, tags, ts, v, perr := parser.Parse(t)
				if perr == nil {
					perr = batch.Add(metric, tags, ts, v)
				}
				if perr != nil {
					fail(lineno, perr.Error(), t)
				} else if batch.Len() >= s.BatchRows {
					if failedFlush() || !handOff() {
						return finish()
					}
				}
			}
		}
		if rerr == io.EOF {
			break
		}
	}
	if batch.Len() > 0 && !failedFlush() {
		handOff()
	}
	return finish()
}
