package cbuild

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// runCTest writes to a fresh report location so a failed invocation can never
// advertise a report left by an earlier one. Report errors are independent of
// the test process exit and retain the caller's previous report.
func (b *builder) runCTest(ctx context.Context, timeout time.Duration, dir, bin string, argv []string,
	report string,
) (res execResult, published string, reportErr error, runErr error) {
	if report == "" {
		res, runErr = b.runTool(ctx, timeout, dir, bin, argv)
		return
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(report), ".ctest-junit-")
	if err != nil {
		reportErr = fmt.Errorf("prepare current JUnit report: %w", err)
		res, runErr = b.runTool(ctx, timeout, dir, bin, argv)
		return
	}
	staged := filepath.Join(stageDir, "report.xml")
	defer func() {
		for _, name := range []string{staged, stageDir} {
			if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				reportErr = errors.Join(reportErr, fmt.Errorf("release staged JUnit report: %w", err))
			}
		}
		if runErr != nil {
			runErr = errors.Join(runErr, reportErr)
		}
	}()
	res, runErr = b.runTool(ctx, timeout, dir, bin, append(argv, "--output-junit", staged))
	if runErr != nil || res.TimedOut || res.Canceled {
		return
	}
	if reportErr = publishJUnitReport(staged, report); reportErr == nil {
		published = report
	}
	return
}

func publishJUnitReport(staged, destination string) error {
	info, err := os.Lstat(staged)
	if err != nil {
		return fmt.Errorf("current JUnit report unavailable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("current JUnit report is not a regular file")
	}
	file, err := os.Open(staged)
	if err != nil {
		return fmt.Errorf("read current JUnit report: %w", err)
	}
	bound, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, bound) {
		return errors.Join(errors.New("current JUnit report identity changed"), statErr, file.Close())
	}
	if err := errors.Join(checkJUnitDocument(file), file.Close()); err != nil {
		return fmt.Errorf("read current JUnit report: %w", err)
	}
	if err := os.Rename(staged, destination); err != nil {
		return fmt.Errorf("publish current JUnit report: %w", err)
	}
	published, err := os.Lstat(destination)
	if err != nil || !os.SameFile(bound, published) {
		return errors.Join(errors.New("published JUnit report identity unavailable"), err)
	}
	return nil
}

func checkJUnitDocument(r io.Reader) error {
	decoder := xml.NewDecoder(r)
	found := false
	for {
		token, err := decoder.Token()
		if err == io.EOF && found {
			return nil
		}
		if err != nil {
			return err
		}
		switch item := token.(type) {
		case xml.StartElement:
			if found || (item.Name.Local != "testsuite" && item.Name.Local != "testsuites") {
				return errors.New("expected a single JUnit testsuite or testsuites root")
			}
			if err := decoder.Skip(); err != nil {
				return err
			}
			found = true
		case xml.CharData:
			if len(bytes.TrimSpace(item)) > 0 {
				return errors.New("unexpected text outside the JUnit report root")
			}
		}
	}
}
