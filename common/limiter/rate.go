package limiter

import (
	"context"
	"errors"

	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"golang.org/x/time/rate"
)

type Writer struct {
	writer  buf.Writer
	limiter *speedPolicy
	ctx     context.Context
}

func (l *Limiter) RateWriter(ctx context.Context, writer buf.Writer, limiter *speedPolicy) buf.Writer {
	return &Writer{ctx: ctx,
		writer:  writer,
		limiter: limiter,
	}
}

func (w *Writer) Close() error {
	return common.Close(w.writer)
}

func (w *Writer) WriteMultiBuffer(mb buf.MultiBuffer) error {
	if err := waitBytes(w.ctx, w.limiter.bucket.Load(), int(mb.Len())); err != nil {
		buf.ReleaseMulti(mb)
		return err
	}
	return w.writer.WriteMultiBuffer(mb)
}

// Reader limits the uplink of a link passed to DispatchLink, which has no
// pipe writer to wrap with RateWriter.
type Reader struct {
	ctx     context.Context
	reader  buf.Reader
	limiter *speedPolicy
}

func (l *Limiter) RateReader(ctx context.Context, reader buf.Reader, limiter *speedPolicy) buf.Reader {
	return &Reader{ctx: ctx,
		reader:  reader,
		limiter: limiter,
	}
}

func (r *Reader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb, err := r.reader.ReadMultiBuffer()
	if !mb.IsEmpty() {
		if waitErr := waitBytes(r.ctx, r.limiter.bucket.Load(), int(mb.Len())); waitErr != nil {
			buf.ReleaseMulti(mb)
			return nil, waitErr
		}
	}
	return mb, err
}

// WaitN rejects requests larger than the burst immediately. Charge them in
// bounded pieces and propagate cancellation rather than forwarding for free.
func waitBytes(ctx context.Context, bucket *rate.Limiter, n int) error {
	if bucket == nil {
		return nil
	}
	for n > 0 {
		step := min(n, bucket.Burst())
		if step < 1 {
			return errors.New("empty rate limiter burst")
		}
		if err := bucket.WaitN(ctx, step); err != nil {
			return err
		}
		n -= step
	}
	return nil
}

func (w *Writer) Interrupt()   { common.Interrupt(w.writer) }
func (r *Reader) Interrupt()   { common.Interrupt(r.reader) }
func (r *Reader) Close() error { return common.Close(r.reader) }
