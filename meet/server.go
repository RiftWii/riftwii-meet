// SPDX-License-Identifier: GPL-3.0-or-later

package meet

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/RiftWii/riftwii-meet/proto"
)

// Serve reads datagrams from conn until ctx ends, answering through core.
// Reads are capped at proto.MaxDatagram+1 bytes so an oversized datagram is
// seen as oversized and dropped. On return it has told every room's members
// the server is shutting down.
func Serve(ctx context.Context, conn *net.UDPConn, core *Core) error {
	send := func(outs []Out) {
		for _, o := range outs {
			if o.Data != nil {
				conn.WriteToUDPAddrPort(o.Data, o.To) // best effort
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				send(core.Sweep())
			}
		}
	}()
	go func() { <-ctx.Done(); conn.SetReadDeadline(time.Now()) }()

	buf := make([]byte, proto.MaxDatagram+1)
	var err error
	for {
		n, from, rerr := conn.ReadFromUDPAddrPort(buf)
		if ctx.Err() != nil {
			break
		}
		if rerr != nil {
			var ne net.Error
			if errors.As(rerr, &ne) && ne.Timeout() {
				continue
			}
			if errors.Is(rerr, net.ErrClosed) {
				err = rerr
				break
			}
			continue // e.g. ICMP-induced errors
		}
		if n > proto.MaxDatagram {
			continue
		}
		send(core.Handle(from, buf[:n]))
	}
	<-done
	send(core.Shutdown())
	return err
}
