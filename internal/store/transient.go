package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"github.com/lib/pq"
	"io"
	"net"
	"strings"
)

func Transient(err error) bool {
	var pe *pq.Error
	if errors.As(err, &pe) {
		c := string(pe.Code)
		return strings.HasPrefix(c, "08") || c == "40001" || c == "40P01" || c == "55P03" || c == "53300" || c == "57014" || c == "57P01" || c == "57P02" || c == "57P03"
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}
