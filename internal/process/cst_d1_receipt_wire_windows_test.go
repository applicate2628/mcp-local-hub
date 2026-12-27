//go:build windows && cst_vptr_probe

package process

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// This private diagnostic wire carries code locations and custody only. No
// field component, raw process pointer, path, or vendor value is admitted.
type cstD1Receipt struct {
	Version              string                 `json:"version"`
	RunNonce             string                 `json:"runNonce"`
	SourceManifestSHA256 string                 `json:"sourceManifestSha256"`
	PreVendorCopySHA256  string                 `json:"preVendorCopySha256"`
	Frames               []cstD1ReceiptFrame    `json:"frames"`
	Debugger             cstD1ReceiptDebugger   `json:"debugger"`
	StrictExit           *cstD1ReceiptExit      `json:"strictExit"`
	Postflight           cstD1ReceiptPostflight `json:"postflight"`
	Status               string                 `json:"status"`
}

type cstD1ReceiptFrame struct {
	Field              string `json:"field"`
	CallsiteRVA        string `json:"callsiteRva"`
	TargetModuleSHA256 string `json:"targetModuleSha256"`
	TargetRVA          string `json:"targetRva"`
}

type cstD1ReceiptDebugger struct {
	Disposition string `json:"disposition"`
	Reaped      bool   `json:"reaped"`
}

type cstD1ReceiptExit struct {
	ExitCode int  `json:"exitCode"`
	TimedOut bool `json:"timedOut"`
}

type cstD1ReceiptPostflight struct {
	SourcePreserved  bool `json:"sourcePreserved"`
	ForeignPreserved bool `json:"foreignPreserved"`
	CopyAudited      bool `json:"copyAudited"`
}

var cstD1ReceiptHash = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func cstD1ValidRVA(value string) bool {
	if !strings.HasPrefix(value, "0x") {
		return false
	}
	n, err := strconv.ParseUint(value[2:], 16, 64)
	return err == nil && n != 0
}

func (receipt cstD1Receipt) validate() error {
	if receipt.Version != "D1StrictObserverReceiptV1" || receipt.RunNonce == "" || len(receipt.RunNonce) > 64 ||
		!cstD1ReceiptHash.MatchString(receipt.SourceManifestSHA256) || !cstD1ReceiptHash.MatchString(receipt.PreVendorCopySHA256) {
		return errors.New("D1 receipt identity or source/copy digest invalid")
	}
	if receipt.StrictExit == nil || !receipt.Debugger.Reaped || !receipt.Postflight.SourcePreserved ||
		!receipt.Postflight.ForeignPreserved || !receipt.Postflight.CopyAudited {
		return errors.New("D1 receipt lacks positive terminal custody")
	}
	if receipt.Status != "PASS:structural_target_localized" || receipt.Debugger.Disposition != "detached" ||
		receipt.StrictExit.ExitCode != 0 || receipt.StrictExit.TimedOut || len(receipt.Frames) != 2 {
		return errors.New("D1 receipt cannot claim structural localization")
	}
	for i, frame := range receipt.Frames {
		want := []string{"E", "H"}[i]
		if frame.Field != want || (frame.CallsiteRVA != "0xe1714c" && frame.CallsiteRVA != "0xe179f2") ||
			!cstD1ReceiptHash.MatchString(frame.TargetModuleSHA256) || !cstD1ValidRVA(frame.TargetRVA) {
			return fmt.Errorf("D1 receipt %s frame binding invalid", want)
		}
	}
	return nil
}

func cstD1WriteReceipt(path string, receipt cstD1Receipt) (retErr error) {
	if err := receipt.validate(); err != nil {
		return err
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if len(data) > 8192 {
		return errors.New("D1 receipt exceeds 8192-byte boundary")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, os.Remove(path))
		}
	}()
	if _, err := f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	return f.Close()
}
