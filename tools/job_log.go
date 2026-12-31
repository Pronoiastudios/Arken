package tools

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

const jobViewLimit = 16 << 10

// Job offsets count raw combined stdout/stderr bytes, never headers, notices
// or exit footers. Grow on demand, then overwrite the oldest bytes in place.
type jobLog struct {
	mu   sync.Mutex
	data []byte
	end  int64
}

func (l *jobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	l.end += int64(n)
	if len(l.data) < bashOutputLimit {
		k := min(len(p), bashOutputLimit-len(l.data))
		l.data = append(l.data, p[:k]...)
		p = p[k:]
	}
	if len(p) > bashOutputLimit {
		p = p[len(p)-bashOutputLimit:]
	}
	if len(p) > 0 {
		start := (l.end - int64(len(p))) % bashOutputLimit
		k := copy(l.data[start:], p)
		copy(l.data, p[k:])
	}
	return n, nil
}

type jobPage struct {
	text            string
	next            int64
	more, truncated bool
}

// Copy just one page while holding the writer lock. A request without an
// offset reads backwards from the end, one with an offset pages forwards.
func (l *jobLog) page(offset *int64, tailLines *int, live bool) (jobPage, error) {
	l.mu.Lock()
	end := l.end
	oldest := end - int64(len(l.data))
	start := max(oldest, end-jobViewLimit)
	if offset != nil {
		if *offset > end {
			l.mu.Unlock()
			return jobPage{}, fmt.Errorf("offset %d exceeds current output size %d", *offset, end)
		}
		start = max(oldest, *offset)
	}
	data := make([]byte, min(end-start, jobViewLimit))
	i := start % bashOutputLimit
	n := copy(data, l.data[i:])
	copy(data[n:], l.data)
	l.mu.Unlock()

	more := start+int64(len(data)) < end
	if more || live {
		// Leave an unfinished character for the next page or write.
		data = BytePrefix(data, len(data))
	}
	next := start + int64(len(data))
	if start > 0 {
		for len(data) > 0 && !utf8.RuneStart(data[0]) {
			start++
			data = data[1:]
		}
	}
	if tailLines != nil {
		// A final newline terminates the last line, without adding an empty one.
		lines := *tailLines
		for i := len(data) - 2; i >= 0; i-- {
			if data[i] == '\n' {
				lines--
				if lines == 0 {
					start += int64(i + 1)
					data = data[i+1:]
					break
				}
			}
		}
	}
	var out strings.Builder
	switch {
	case offset != nil && start > *offset:
		fmt.Fprintf(&out, "[%d bytes unavailable, resuming at %d]\n", start-*offset, start)
	case offset == nil && oldest > 0:
		fmt.Fprintf(&out, "[output retention truncated to latest 1 MiB, showing from offset %d]\n", start)
	case offset == nil && start > 0:
		out.WriteString("[earlier output omitted from this view]\n")
	}
	text, binary := shellText(string(data))
	out.WriteString(text)
	return jobPage{text: out.String(), next: next, more: more, truncated: binary || oldest > 0}, nil
}
