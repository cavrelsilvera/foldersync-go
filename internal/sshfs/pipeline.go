package sshfs

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/pkg/sftp"

	"foldersync/internal/remote"
)

// Both directions keep a sliding window of SFTP requests in flight: a new
// request goes out as soon as the oldest one is answered, so the link never
// idles for a round trip. Reads keep pipelineRequests packets in flight. An
// upload starts there and widens to about one second of its measured speed,
// up to uploadRequests packets, so a fast link with a long round trip fills
// up while a slow one never queues more than a second of data, and pausing
// stays quick. A file smaller than the window simply uses fewer packets.

// uploadWindow returns how many packets an upload keeps in flight after it
// confirmed bytes in elapsed time.
func uploadWindow(bytes int64, elapsed time.Duration) int {
	if elapsed <= 0 {
		return pipelineRequests
	}
	perSecond := float64(bytes) / elapsed.Seconds()
	return int(min(max(perSecond/packetSize, pipelineRequests), uploadRequests))
}

// windowSample is how often an upload measures its speed.
const windowSample = 250 * time.Millisecond

var packets = sync.Pool{New: func() any {
	b := make([]byte, packetSize)
	return &b
}}

type sentPacket struct {
	done chan error
	buf  *[]byte
	n    int
}

// writeWindow uploads source to f from offset. It returns the bytes the
// server confirmed in order. After an error, later packets may already be on
// the server, but never further than pipelineWindow past the confirmed bytes.
func writeWindow(ctx context.Context, f *sftp.File, p string, source io.Reader, offset, size int64, limit *remote.Limiter, report func(int64)) (int64, error) {
	confirmed := offset
	var pending []sentPacket
	window := pipelineRequests
	markTime, markBytes := time.Now(), offset
	settle := func() error {
		head := pending[0]
		pending = pending[1:]
		err := <-head.done
		packets.Put(head.buf)
		if err != nil {
			return fmt.Errorf("SFTP could not write to temporary upload file %q at byte %d: %w", p, confirmed, translate(err))
		}
		confirmed += int64(head.n)
		if report != nil {
			report(confirmed)
		}
		if now := time.Now(); now.Sub(markTime) >= windowSample {
			window = uploadWindow(confirmed-markBytes, now.Sub(markTime))
			markTime, markBytes = now, confirmed
		}
		return nil
	}
	var failed error
	for next := offset; next < size && failed == nil; {
		want := int(min(int64(limit.Chunk(packetSize)), size-next))
		if failed = limit.Wait(ctx, want); failed != nil {
			break
		}
		for len(pending) >= window && failed == nil {
			failed = settle()
		}
		if failed != nil {
			break
		}
		buf := packets.Get().(*[]byte)
		n, err := io.ReadFull(source, (*buf)[:want])
		if n == 0 {
			packets.Put(buf)
		} else {
			done, at := make(chan error, 1), next
			go func() {
				_, err := f.WriteAt((*buf)[:n], at)
				done <- err
			}()
			pending = append(pending, sentPacket{done, buf, n})
			next += int64(n)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break // the source is shorter than size; the caller reports it
		}
		if err != nil {
			failed = fmt.Errorf("could not read the local source file: %w", err)
		}
	}
	// Every request gets its answer before the caller closes the file.
	for len(pending) > 0 {
		if err := settle(); err != nil && failed == nil {
			failed = err
		}
		if failed != nil {
			for _, rest := range pending {
				<-rest.done
			}
			pending = nil
		}
	}
	return confirmed - offset, failed
}

type readReply struct {
	n   int
	err error
}

type askedPacket struct {
	done chan readReply
	buf  *[]byte
	want int
}

// readWindow reads [next, end) of a server file. It hands out the bytes in
// order, so a local partial is always a contiguous prefix. Each request is
// one packet, which the library completes when a server answers with less
// than it was asked for.
type readWindow struct {
	ctx       context.Context
	file      *sftp.File
	limit     *remote.Limiter
	next, end int64
	pending   []askedPacket
	buf       *[]byte
	data      []byte
	err       error
}

func (r *readWindow) ask() error {
	for len(r.pending) < pipelineRequests && r.next < r.end {
		want := int(min(int64(r.limit.Chunk(packetSize)), r.end-r.next))
		if len(r.pending) == 0 {
			// Nothing is on its way, so the reader has to wait for the rate.
			if err := r.limit.Wait(r.ctx, want); err != nil {
				return err
			}
		} else if !r.limit.TryTake(want) {
			return nil
		}
		buf := packets.Get().(*[]byte)
		done, at := make(chan readReply, 1), r.next
		go func() {
			n, err := r.file.ReadAt((*buf)[:want], at)
			done <- readReply{n, err}
		}()
		r.pending = append(r.pending, askedPacket{done, buf, want})
		r.next += int64(want)
	}
	return nil
}

func (r *readWindow) Read(b []byte) (int, error) {
	for len(r.data) == 0 {
		if r.buf != nil {
			packets.Put(r.buf)
			r.buf = nil
		}
		if r.err == nil {
			r.err = r.ctx.Err()
		}
		if r.err == nil {
			r.err = r.ask()
		}
		if r.err != nil {
			return 0, r.err
		}
		if len(r.pending) == 0 {
			r.err = io.EOF
			return 0, io.EOF
		}
		head := r.pending[0]
		r.pending = r.pending[1:]
		reply := <-head.done
		r.buf, r.data = head.buf, (*head.buf)[:reply.n]
		if reply.n < head.want {
			// The data before the gap is still good; the error follows it.
			r.err = reply.err
			if r.err == nil || r.err == io.EOF {
				r.err = io.ErrUnexpectedEOF
			}
		}
	}
	n := copy(b, r.data)
	r.data = r.data[n:]
	return n, nil
}

// Close answers when the server has replied to every outstanding request.
func (r *readWindow) Close() error {
	err := r.file.Close()
	for _, rest := range r.pending {
		<-rest.done
	}
	r.pending = nil
	return err
}
