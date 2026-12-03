package main

import (
	"bytes"
	"io"
	"net/http"
)

func errorEvent(name string) bool { return name == "error" || name == "response.failed" }

// A blank line dispatches the event. A CR and its LF may arrive in two reads.
func endsEvent(o *nativeObserver, part []byte) bool {
	if o.largeLine {
		return false
	}
	if len(o.line) == 0 {
		return bytes.Equal(part, []byte("\n")) || bytes.Equal(part, []byte("\r\n"))
	}
	return bytes.Equal(o.line, []byte("\r")) && bytes.Equal(part, []byte("\n"))
}

// An explicit error can carry plain diagnostics, numbers or several data lines.
// The native observer already joins those lines under its bounded evidence budget.
func writeErrorEventData(w io.Writer, o *nativeObserver, newline []byte) error {
	if len(o.frame) == 0 && !o.largeFrame {
		return nil
	}
	data := genericNativeError(o)
	if !o.largeFrame && len(o.frame) <= maxErrorBody {
		data = protectErrorData(o.frame, o)
	}
	var wire bytes.Buffer
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		wire.WriteString("data: ")
		wire.Write(line)
		wire.Write(newline)
	}
	_, err := wire.WriteTo(w)
	return err
}

func copyErrorEventPart(w io.Writer, o *nativeObserver, part []byte, end bool) error {
	var err error
	if end {
		name := o.eventName
		hasData := len(o.frame) > 0 || o.largeFrame
		newline := part
		if bytes.Equal(o.line, []byte{'\r'}) { // CR and LF arrived in separate reads.
			newline = []byte("\r\n")
		}
		err = writeErrorEventData(w, o, newline)
		if err == nil {
			_, err = w.Write(newline)
		}
		o.feed(part)
		if hasData && errorEvent(name) && !o.failed {
			o.protocolError(nil, name)
		}
		return err
	}
	if part[len(part)-1] == '\n' && !o.largeLine && len(o.line)+len(part) <= maxErrorBody {
		line := append(o.line, part...)
		field, value, _ := bytes.Cut(line, []byte{':'})
		nativeLabel := bytes.Equal(field, []byte("event")) && errorEvent(string(bytes.TrimSpace(value)))
		if !bytes.Equal(field, []byte("data")) && (nativeLabel || !o.containsCredential(string(line))) {
			_, err = w.Write(line)
		}
	}
	o.feed(part)
	return err
}

// A credential match is also legal model output. Keep both representations of
// just the suffix after a match until the observer classifies this event.
type matchedEvent struct {
	matcher          *streamPrivacy
	original, masked bytes.Buffer
	masking          bool // the frame was declared unsafe or exhausted the observation window
}

func (m *matchedEvent) write(w io.Writer, part []byte, end, failed bool) error {
	raw, clean, firstMatch := m.matcher.scan(part, end)
	holding := m.original.Len() != 0
	if !holding && firstMatch > 0 {
		if _, err := w.Write(raw[:firstMatch]); err != nil {
			return err
		}
		raw, clean = raw[firstMatch:], clean[firstMatch:]
	}
	// Well-formed tool deltas can exceed the HTTP error budget. Give the native
	// observer its whole evidence window to distinguish output from a failure.
	if holding && m.original.Len()+len(raw) > evidenceLimit {
		m.masking = true
	}
	switch {
	case failed || m.masking:
		if _, err := m.masked.WriteTo(w); err != nil {
			return err
		}
		m.original.Reset()
		raw = clean
	case holding || firstMatch >= 0:
		m.original.Write(raw)
		if !end {
			m.masked.Write(clean)
			return nil
		}
		raw = m.original.Bytes()
		m.original.Reset()
		m.masked.Reset()
	}
	if end {
		m.masking = false
	}
	if len(raw) != 0 {
		_, err := w.Write(raw)
		return err
	}
	return nil
}

func copyProtectedStream(w http.ResponseWriter, body io.Reader, o *nativeObserver, httpFailure bool) error {
	pending := matchedEvent{matcher: newStreamPrivacy(o.credentials)}
	captureErrorFrame := false
	controller := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := body.Read(buf)
		for chunk := buf[:n]; len(chunk) > 0; {
			lineEnd := bytes.IndexByte(chunk, '\n')
			part := chunk
			if lineEnd >= 0 {
				part = chunk[:lineEnd+1]
			}
			chunk = chunk[len(part):]
			end := endsEvent(o, part)
			var err error
			// When a late event field follows data already forwarded, finish that
			// frame with the streaming filter instead of sending its data twice.
			captureErrorFrame = captureErrorFrame || httpFailure || errorEvent(o.eventName) && len(o.frame) == 0 && !o.largeFrame
			if captureErrorFrame {
				if pending.original.Len() > 0 || len(pending.matcher.tail) > 0 {
					err = pending.write(w, nil, true, true)
				}
				if err == nil {
					err = copyErrorEventPart(w, o, part, end)
				}
			} else {
				name := o.eventName
				unclassified := end && o.largeFrame
				o.feed(part)
				if end && errorEvent(name) && !o.failed {
					o.protocolError(nil, name)
				}
				err = pending.write(w, part, end, o.failed || unclassified)
			}
			if end {
				captureErrorFrame = false
			}
			if err != nil {
				return err
			}
			if o.terminal {
				return controller.Flush()
			}
		}
		if n > 0 {
			if err := controller.Flush(); err != nil {
				return err
			}
		}
		if readErr != nil {
			if err := pending.write(w, nil, true, true); err != nil {
				return err
			}
			if (httpFailure || captureErrorFrame || errorEvent(o.eventName)) && (len(o.line) != 0 || len(o.frame) != 0 || o.largeLine || o.largeFrame || o.eventName != "") {
				// A late event name can follow complete data already sent. Dispatch
				// that protected data on its own, without inserting a second payload.
				suffix := "\n"
				if httpFailure || captureErrorFrame || len(o.frame) == 0 && !o.largeFrame {
					// Captured data never reached the caller. A truncated scalar or
					// escape may be part of a credential, so use a complete local error.
					suffix = "data: " + string(genericNativeError(o)) + "\n\n"
				} else if len(o.line) > 0 && !bytes.Equal(o.line, []byte{'\r'}) || o.largeLine {
					suffix = "\n\n" // Terminate a partial final line before dispatching.
				}
				if _, err := io.WriteString(w, suffix); err != nil {
					return err
				}
			}
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}
