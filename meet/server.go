// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// writeTimeout bounds each batch of replies, so a stuck socket cannot hold
// up the read loop, the sweep or shutdown.
const writeTimeout = 250 * time.Millisecond

// Serve reads datagrams from conn until ctx ends or the socket fails,
// answering through core. Reads are capped at proto.MaxDatagram+1 bytes so
// an oversized datagram is seen as oversized and dropped. Serve does not
// close conn: before returning it tells every room's members the server is
// shutting down, which needs the socket open, and the caller closes it.
func Serve(ctx context.Context, conn *net.UDPConn, core *Core) error {
	send := func(outs []Out) {
		if len(outs) == 0 {
			return
		}
		conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		for _, o := range outs {
			if o.Data != nil {
				if _, err := conn.WriteToUDPAddrPort(o.Data, o.To); err != nil && errors.Is(err, net.ErrClosed) {
					return
				}
			}
		}
	}
	// Both helper goroutines run on a child context that Serve cancels
	// itself before waiting, so a socket error cannot leave it waiting.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				send(core.Sweep())
			}
		}
	}()
	go func() { <-cctx.Done(); conn.SetReadDeadline(time.Now()) }()

	buf := make([]byte, proto.MaxDatagram+1)
	var err error
	for cctx.Err() == nil {
		n, from, rerr := conn.ReadFromUDPAddrPort(buf)
		if cctx.Err() != nil {
			break
		}
		if rerr != nil {
			var ne net.Error
			switch {
			case errors.As(rerr, &ne) && ne.Timeout():
			case errors.Is(rerr, net.ErrClosed):
				err = rerr
				cancel()
			default:
				time.Sleep(5 * time.Millisecond) // e.g. ICMP-induced errors; never spin
			}
			continue
		}
		if n > proto.MaxDatagram {
			continue
		}
		send(core.Handle(from, buf[:n]))
	}
	cancel()
	<-done
	send(core.Shutdown())
	return err
}
