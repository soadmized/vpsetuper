package hostname

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/cockroachdb/errors"
)

var hostnameLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?$`)

func Read(ctx context.Context, input *os.File, log io.Writer) (string, error) {
	type result struct {
		name string
		err  error
	}

	ready := make(chan result, 1)

	go func() {
		name, err := readHostname(input, log, isTerminal(input))
		ready <- result{name, err}
	}()

	select {
	case answer := <-ready:
		return answer.name, answer.err
	case <-ctx.Done():
		return "", errors.Wrap(ctx.Err(), "read hostname from stdin")
	}
}

func readHostname(input io.Reader, log io.Writer, terminal bool) (string, error) {
	reader := bufio.NewReaderSize(input, 256)

	for {
		if terminal {
			_, _ = fmt.Fprint(log, "Hostname: ")
		}

		line, long, err := reader.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", errors.New("expected a hostname on stdin")
			}

			return "", errors.Wrap(err, "read hostname line")
		}

		name := strings.TrimSpace(string(line))
		if !long && validHostname(name) {
			return strings.ToLower(name), nil
		}

		if !terminal {
			return "", errors.New("expected a dns hostname of up to 64 bytes")
		}

		_, _ = fmt.Fprintln(log, "Enter a DNS hostname of up to 64 bytes.")

		for long {
			_, long, err = reader.ReadLine()
			if err != nil {
				return "", errors.Wrap(err, "discard oversized hostname line")
			}
		}
	}
}

func validHostname(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if len(label) > 63 || !hostnameLabel.MatchString(label) {
			return false
		}
	}

	return true
}
