//go:build windows

package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

type productDispatchCreation struct {
	ctx    context.Context
	writer windows.Handle
	verify func(context.Context, uintptr) error
}

// StartProvisionalWithProductDispatch uses the existing dedicated Job creator.
// It borrows the writer only until return, and inherits one duplicate only in
// the suspended process. Verify is given the retained original Launcher handle
// before resume. No Product witness is accepted by this creation operation.
func StartProvisionalWithProductDispatch(ctx context.Context, job *Job, cmd *exec.Cmd, writer *os.File,
	verify func(context.Context, uintptr) error, retain func(*ProvisionalProcess) error,
) (*ProvisionalProcess, error) {
	if ctx == nil || writer == nil || verify == nil {
		return nil, &ProvisionalNoProcessError{cause: errors.New("bounded Product dispatch creation requires a writer and Launcher verifier")}
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil, &ProvisionalNoProcessError{cause: errors.New("Product dispatch creation requires a deadline")}
	}
	if err := ctx.Err(); err != nil {
		return nil, &ProvisionalNoProcessError{cause: err}
	}
	for _, standard := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
		if standard != nil && standard.Fd() == writer.Fd() {
			return nil, &ProvisionalNoProcessError{cause: errors.New("Product dispatch writer must be private")}
		}
	}
	if kind, err := windows.GetFileType(windows.Handle(writer.Fd())); err != nil || kind != windows.FILE_TYPE_PIPE {
		return nil, &ProvisionalNoProcessError{cause: errors.New("Product dispatch writer must be a pipe")}
	}
	return startProvisionalWithCreatorPreparation(ctx, job, cmd, retain,
		func(cmd *exec.Cmd) (containedChild, func() error, error) {
			return job.prepareCreatorStartWithLaunch(cmd, func(child *provisionalWindowsChild) error {
				return startProductDispatchLauncher(ctx, child, writer, verify)
			})
		})
}

func startProductDispatchLauncher(ctx context.Context, child *provisionalWindowsChild, writer *os.File,
	verify func(context.Context, uintptr) error,
) (retErr error) {
	duplicate, err := duplicateInheritableHandle(writer)
	if err != nil {
		return err
	}
	defer func() {
		if err := windows.CloseHandle(duplicate); err != nil {
			if child.process != 0 {
				err = errors.Join(ErrSpawnPostCreate, err)
			}
			retErr = errors.Join(retErr, err)
		}
	}()
	cmd := child.cmd
	previous := cmd.Env
	env := make([]string, 0, len(cmd.Environ())+1)
	for _, entry := range cmd.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(name, ProductDispatchHandleEnv) {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, ProductDispatchHandleEnv+"="+strconv.FormatUint(uint64(duplicate), 10))
	defer func() { cmd.Env = previous }()
	return startPreparedProvisionalWithJobOptions(child, nil, &productDispatchCreation{
		ctx:    ctx,
		writer: duplicate,
		verify: verify,
	})
}
