// Package redisping checks Redis reachability with a raw RESP PING, so
// readiness does not depend on queue-library internals.
package redisping

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

func cmd(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	return b.String()
}

// Ping dials addr, authenticates when password is set and expects +PONG.
func Ping(ctx context.Context, addr, username, password string, tlsCfg *tls.Config) error {
	d := &net.Dialer{Timeout: 2 * time.Second}
	var conn net.Conn
	var err error
	if tlsCfg != nil {
		conn, err = (&tls.Dialer{NetDialer: d, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	}

	rd := bufio.NewReader(conn)
	if password != "" {
		auth := cmd("AUTH", password)
		if username != "" {
			auth = cmd("AUTH", username, password)
		}
		if _, err := conn.Write([]byte(auth)); err != nil {
			return err
		}
		if line, err := rd.ReadString('\n'); err != nil || !strings.HasPrefix(line, "+OK") {
			return errors.New("redis auth failed")
		}
	}
	if _, err := conn.Write([]byte(cmd("PING"))); err != nil {
		return err
	}
	line, err := rd.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "+PONG") {
		return errors.New("unexpected redis reply")
	}
	return nil
}
