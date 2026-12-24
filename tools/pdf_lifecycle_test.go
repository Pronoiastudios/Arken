package tools

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type lifecyclePDF struct {
	pages func() int
	text  func(int) (string, error)
	close func() error
}

func (d *lifecyclePDF) NumPage() int               { return d.pages() }
func (d *lifecyclePDF) Text(n int) (string, error) { return d.text(n) }
func (d *lifecyclePDF) Close() error               { return d.close() }

func TestPDFCancellationWaitsForNativeCallBeforeClosing(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancel"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				parent, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
			}
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			pageCalls, closeCalls := 0, 0
			doc := &lifecyclePDF{
				pages: func() int { return 2 },
				text: func(int) (string, error) {
					pageCalls++
					close(entered)
					<-release
					return "native result after cancellation", nil
				},
				close: func() error { closeCalls++; return nil },
			}
			done := make(chan error, 1)
			go func() {
				_, _, err := extractPDFTextWithOpener(parent, []byte("synthetic"), 4096, pdfExtractTimeout, func([]byte) (pdfDocument, error) { return doc, nil })
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("extraction stopped before the native-call fixture: %v", err)
			case <-time.After(time.Second):
				t.Fatal("native-call fixture was never entered")
			}
			if deadline {
				<-parent.Done()
			} else {
				cancel()
			}
			select {
			case err := <-done:
				t.Fatalf("returned while native call still owned the document: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case err := <-done:
				if !errors.Is(err, parent.Err()) {
					t.Fatalf("cancellation cause lost: %v", err)
				}
				if pageCalls != 1 || closeCalls != 1 {
					t.Fatalf("page calls=%d close calls=%d", pageCalls, closeCalls)
				}
			case <-time.After(time.Second):
				t.Fatal("did not settle after native call returned")
			}
		})
	}
}

func TestPDFCancellationBoundariesAndCleanup(t *testing.T) {
	for _, phase := range []string{"before-open", "open", "page-count", "page", "close", "page-error", "page-panic", "close-error", "page-limit"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opened, counted, read, closed := 0, 0, 0, 0
			doc := &lifecyclePDF{
				pages: func() int {
					counted++
					if phase == "page-count" {
						cancel()
					}
					if phase == "page-limit" {
						return pdfExtractMaxPages + 1
					}
					return 2
				},
				text: func(int) (string, error) {
					read++
					switch phase {
					case "page":
						cancel()
						return "", errors.New("native error while canceling")
					case "page-error":
						return "", errors.New("bad page")
					case "page-panic":
						panic("synthetic Go panic")
					}
					return "text", nil
				},
				close: func() error {
					closed++
					if phase == "close" {
						cancel()
					}
					if phase == "close-error" {
						return errors.New("cleanup failed")
					}
					return nil
				},
			}
			if phase == "before-open" {
				cancel()
			}
			text, _, err := extractPDFTextWithOpener(ctx, []byte("synthetic"), 4096, pdfExtractTimeout, func([]byte) (pdfDocument, error) {
				opened++
				if phase == "open" {
					cancel()
				}
				return doc, nil
			})
			if err == nil || text != "" {
				t.Fatalf("failed/canceled extraction reported success: %q %v", text, err)
			}
			if ctx.Err() != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation hidden: %v", err)
			}
			if phase == "before-open" {
				if opened != 0 || closed != 0 {
					t.Fatal("opened canceled work")
				}
				return
			}
			if closed != 1 {
				t.Fatalf("document closed %d times", closed)
			}
			if phase == "open" && counted != 0 {
				t.Fatal("counted pages after cancellation")
			}
			if (phase == "page-count" || phase == "page-limit") && read != 0 {
				t.Fatal("read after cancel/limit")
			}
			if (phase == "page" || phase == "page-error" || phase == "page-panic") && read != 1 {
				t.Fatal("started another page after failure")
			}
			if phase == "page-limit" && !strings.Contains(err.Error(), "limit") {
				t.Fatal(err)
			}
		})
	}
}

func TestPDFOwnBudgetStopsAfterNativeCall(t *testing.T) {
	read, closed := 0, 0
	doc := &lifecyclePDF{pages: func() int { return 2 }, text: func(int) (string, error) { read++; time.Sleep(30 * time.Millisecond); return "late text", nil }, close: func() error { closed++; return nil }}
	text, _, err := extractPDFTextWithOpener(context.Background(), []byte("synthetic"), 4096, 10*time.Millisecond, func([]byte) (pdfDocument, error) { return doc, nil })
	if !errors.Is(err, context.DeadlineExceeded) || text != "" || read != 1 || closed != 1 {
		t.Fatalf("budget lifecycle: text=%q err=%v read=%d closed=%d", text, err, read, closed)
	}
}
