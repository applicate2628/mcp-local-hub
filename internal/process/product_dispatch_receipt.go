package process

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	productDispatchFrameSize = 16
	productDispatchFrameTag  = "MPD\x01"
)

var errInvalidProductDispatchFrame = errors.New("invalid Product dispatch frame")

// ProductDispatchIdentity is a decoded data record, not ownership proof.
// Its consumer must bind it to the admitted launcher channel, original
// creator Job, current generation, and a fresh listener observation.
type ProductDispatchIdentity struct {
	PID                 uint32
	NativeBirthFILETIME uint64
}

// EncodeProductDispatchFrame creates a single versioned receipt from the
// native identity supplied by an already admitted Product creation.
func EncodeProductDispatchFrame(identity ContainedRootIdentity) ([productDispatchFrameSize]byte, error) {
	var frame [productDispatchFrameSize]byte
	if !identity.Known || identity.PID <= 0 || uint64(identity.PID) > uint64(^uint32(0)) ||
		identity.NativeBirthFILETIME == 0 {
		return frame, errInvalidProductDispatchFrame
	}
	copy(frame[:4], productDispatchFrameTag)
	binary.LittleEndian.PutUint32(frame[4:8], uint32(identity.PID))
	binary.LittleEndian.PutUint64(frame[8:], identity.NativeBirthFILETIME)
	return frame, nil
}

// DecodeProductDispatchFrame requires exactly one frame followed by EOF. It
// reads at most one byte beyond the frame to distinguish a trailing record.
// The channel owner is responsible for bounding and closing a blocking reader.
func DecodeProductDispatchFrame(input io.Reader) (ProductDispatchIdentity, error) {
	var frame [productDispatchFrameSize + 1]byte
	if input == nil {
		return ProductDispatchIdentity{}, errInvalidProductDispatchFrame
	}
	n, err := io.ReadFull(input, frame[:])
	if n != productDispatchFrameSize || err != io.ErrUnexpectedEOF || string(frame[:4]) != productDispatchFrameTag {
		return ProductDispatchIdentity{}, errInvalidProductDispatchFrame
	}
	identity := ProductDispatchIdentity{
		PID:                 binary.LittleEndian.Uint32(frame[4:8]),
		NativeBirthFILETIME: binary.LittleEndian.Uint64(frame[8:16]),
	}
	if identity.PID == 0 || identity.NativeBirthFILETIME == 0 {
		return ProductDispatchIdentity{}, errInvalidProductDispatchFrame
	}
	return identity, nil
}
