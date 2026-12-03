package process

import (
	"bytes"
	"testing"
)

func TestProductDispatchIdentityFrameIsExactlyOneRecord(t *testing.T) {
	const pid, birth = 123, 456
	frame, err := EncodeProductDispatchFrame(ContainedRootIdentity{PID: pid, NativeBirthFILETIME: birth, Known: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeProductDispatchFrame(bytes.NewReader(frame[:]))
	if err != nil || got.PID != pid || got.NativeBirthFILETIME != birth {
		t.Fatalf("valid identity: %+v, %v", got, err)
	}

	wrongVersion := frame
	wrongVersion[0]++
	noPID := frame
	clear(noPID[4:8])
	noBirth := frame
	clear(noBirth[8:])
	for _, tc := range []struct {
		name string
		wire []byte
	}{
		{"missing", nil},
		{"truncated", frame[:len(frame)-1]},
		{"trailing", append(append([]byte(nil), frame[:]...), 0)},
		{"duplicate frame", append(append([]byte(nil), frame[:]...), frame[:]...)},
		{"unsupported version", wrongVersion[:]},
		{"zero PID", noPID[:]},
		{"zero birth", noBirth[:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeProductDispatchFrame(bytes.NewReader(tc.wire))
			if err == nil || got != (ProductDispatchIdentity{}) {
				t.Fatalf("invalid frame acquired identity: %+v, %v", got, err)
			}
		})
	}
	if _, err := EncodeProductDispatchFrame(ContainedRootIdentity{PID: pid, NativeBirthFILETIME: birth}); err == nil {
		t.Fatal("unverified original process was encoded")
	}
}

type dispatchFrameCountReader struct {
	n int
}

func (r *dispatchFrameCountReader) Read(p []byte) (int, error) {
	r.n += len(p)
	clear(p)
	return len(p), nil
}

func TestProductDispatchFrameBoundsOversizeRead(t *testing.T) {
	in := &dispatchFrameCountReader{}
	got, err := DecodeProductDispatchFrame(in)
	if err == nil || got != (ProductDispatchIdentity{}) || in.n != productDispatchFrameSize+1 {
		t.Fatalf("bounded malformed read: got=%+v err=%v read=%d", got, err, in.n)
	}
}
