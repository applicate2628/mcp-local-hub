package process

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ProductDispatchHandleEnv identifies the private one-shot pipe handle. The
// environment advertisement is not proof of Product identity or ownership.
const ProductDispatchHandleEnv = "MCPHUB_PRIVATE_PRODUCT_DISPATCH_HANDLE"

var (
	errInvalidProductDispatchHandle = errors.New("invalid inherited Product dispatch pipe handle")
	productDispatchHandleMu         sync.Mutex
)

// TakeInheritedProductDispatchWriter consumes the launcher advertisement
// before validation. Only an inheritable, non-standard pipe handle is taken;
// a rejected handle is never closed or otherwise adopted.
func TakeInheritedProductDispatchWriter() (*os.File, error) {
	productDispatchHandleMu.Lock()
	defer productDispatchHandleMu.Unlock()
	raw, present := os.LookupEnv(ProductDispatchHandleEnv)
	if !present {
		return nil, nil
	}
	if err := os.Unsetenv(ProductDispatchHandleEnv); err != nil {
		return nil, errInvalidProductDispatchHandle
	}
	if len(raw) == 0 || len(raw) > 20 || raw[0] == '0' {
		return nil, errInvalidProductDispatchHandle
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return nil, errInvalidProductDispatchHandle
		}
	}
	n, err := strconv.ParseUint(raw, 10, strconv.IntSize)
	// Windows pseudo-handles are negative. Refuse the high end of the
	// 32-bit range as well, including zero-extended pseudo-handle values.
	if err != nil || n >= 0xfffffff0 || n < 4 {
		return nil, errInvalidProductDispatchHandle
	}
	h := windows.Handle(n)
	if h == windows.Handle(syscall.Stdin) || h == windows.Handle(syscall.Stdout) || h == windows.Handle(syscall.Stderr) {
		return nil, errInvalidProductDispatchHandle
	}
	for _, id := range [...]uint32{windows.STD_INPUT_HANDLE, windows.STD_OUTPUT_HANDLE, windows.STD_ERROR_HANDLE} {
		if standard, err := windows.GetStdHandle(id); err != nil || standard == h {
			return nil, errInvalidProductDispatchHandle
		}
	}
	var flags uint32
	if err := productDispatchHandleInformation(h, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT == 0 {
		return nil, errInvalidProductDispatchHandle
	}
	if typ, err := windows.GetFileType(h); err != nil || typ != windows.FILE_TYPE_PIPE {
		return nil, errInvalidProductDispatchHandle
	}
	if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, errInvalidProductDispatchHandle
	}
	return os.NewFile(uintptr(h), "private-product-dispatch"), nil
}

// SendProductDispatchFrame owns writer even on refusal. It writes one data
// record and closes the pipe. The writer must be private to this dispatch.
func SendProductDispatchFrame(ctx context.Context, writer *os.File, identity ContainedRootIdentity) error {
	return withProductDispatchFile(ctx, writer, func() error {
		frame, err := EncodeProductDispatchFrame(identity)
		if err != nil {
			return err
		}
		n, err := writer.Write(frame[:])
		if err == nil && n != len(frame) {
			return io.ErrShortWrite
		}
		return err
	})
}

var getProductDispatchHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

func productDispatchHandleInformation(h windows.Handle, flags *uint32) error {
	ok, _, err := getProductDispatchHandleInformation.Call(uintptr(h), uintptr(unsafe.Pointer(flags)))
	if ok == 0 {
		return err
	}
	return nil
}
