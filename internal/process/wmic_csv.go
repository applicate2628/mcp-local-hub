package process

import (
	"bufio"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// WmicProcessCSVFields is the shared comma-tolerant parse result for WMIC
// process rows that contain CommandLine, CreationDate, and ExecutablePath,
// followed by a caller-defined fixed-width tail.
type WmicProcessCSVFields struct {
	CommandLine    string
	CreationDate   string
	ExecutablePath string
	Tail           []string
}

// WmicCSVHeader is a parsed WMIC /format:csv header. WMIC's emitted column
// order is the source of truth; callers should not assume the requested
// property order survived.
type WmicCSVHeader struct {
	columns []string
	index   map[string]int
}

var wmicCreationDateRE = regexp.MustCompile(`^\d{14}\.\d+[+-]\d+$`)

// ReadWmicCSVRecords reads WMIC/PowerShell CSV output into logical records.
// CommandLine can contain an embedded newline when the producer quotes it, so a
// plain line scanner would split one process row into multiple records.
func ReadWmicCSVRecords(r io.Reader) ([]string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}

	var records []string
	var header WmicCSVHeader
	for len(lines) > 0 {
		end, closed := wmicCSVRecordEnd(lines)
		record := strings.Join(lines[:end], "\n")
		if len(header.columns) == 0 {
			header, _ = ParseWmicCSVHeader(record, "Node", "CommandLine")
		}
		if len(header.columns) > 0 && end > 1 && (!closed || !validWmicCSVProcessRecord(record, header)) {
			// An unterminated or malformed row can consume later records.
			// Prefer the complete spanning row before looking for successors.
			for next := 1; next < end; next++ {
				successorEnd, successorClosed := wmicCSVRecordEnd(lines[next:])
				if successorClosed && validWmicCSVProcessRecord(strings.Join(lines[next:next+successorEnd], "\n"), header) {
					end = next
					record = strings.Join(lines[:end], "\n")
					break
				}
			}
		}
		records = append(records, record)
		lines = lines[end:]
	}
	return records, scanner.Err()
}

func wmicCSVRecordEnd(lines []string) (end int, closed bool) {
	inQuote := false
	for i, line := range lines {
		inQuote = scanWmicCSV(line, inQuote, nil)
		if !inQuote {
			return i + 1, true
		}
	}
	return len(lines), false
}

func validWmicCSVProcessRecord(record string, header WmicCSVHeader) bool {
	row, ok := ParseWmicProcessCSVRecord(record, header)
	return ok && row["Node"] != ""
}

// ParseWmicCSVHeader parses and validates a WMIC header line. required names
// are case-sensitive WMI property names plus the synthetic Node column.
func ParseWmicCSVHeader(line string, required ...string) (WmicCSVHeader, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return WmicCSVHeader{}, false
	}
	fields := SplitWmicCSVLine(line)
	if len(fields) == 0 {
		return WmicCSVHeader{}, false
	}
	columns := make([]string, 0, len(fields))
	index := make(map[string]int, len(fields))
	for _, f := range fields {
		name := strings.TrimSpace(f)
		if name == "" {
			return WmicCSVHeader{}, false
		}
		if _, exists := index[name]; exists {
			return WmicCSVHeader{}, false
		}
		index[name] = len(columns)
		columns = append(columns, name)
	}
	for _, name := range required {
		if _, ok := index[name]; !ok {
			return WmicCSVHeader{}, false
		}
	}
	return WmicCSVHeader{columns: columns, index: index}, true
}

// ParseWmicProcessCSVRecord maps one process CSV record by the emitted header.
// CommandLine and ExecutablePath are variable-width because legacy WMIC can
// leave comma-bearing values unquoted; fixed columns are anchored by their
// header positions and value shape.
func ParseWmicProcessCSVRecord(line string, header WmicCSVHeader) (map[string]string, bool) {
	line = strings.Trim(line, "\r\n")
	if strings.TrimSpace(line) == "" || len(header.columns) == 0 {
		return nil, false
	}
	fields := SplitWmicCSVLine(line)
	if len(fields) < len(header.columns) {
		return nil, false
	}
	out := make(map[string]string, len(header.columns))
	if !assignWmicRecordFields(header.columns, fields, 0, 0, out) {
		return nil, false
	}
	return out, true
}

// ParseWmicProcessCSVFields parses a single WMIC /format:csv process row whose
// middle fields are CommandLine, CreationDate, ExecutablePath. WMIC does not
// reliably quote comma-bearing CommandLine or ExecutablePath values, so callers
// must not use csv.Reader/header indexes for this shape. This parser anchors
// the fixed-width tail from the right, scans left for the CIM CreationDate
// field, then rejoins the CommandLine and ExecutablePath spans around it.
func ParseWmicProcessCSVFields(line string, tailCount int) (WmicProcessCSVFields, bool) {
	line = strings.TrimSpace(line)
	if line == "" || tailCount < 0 || strings.HasPrefix(line, "Node,") {
		return WmicProcessCSVFields{}, false
	}
	fields := SplitWmicCSVLine(line)
	if len(fields) < 3+tailCount {
		return WmicProcessCSVFields{}, false
	}

	tailStart := len(fields) - tailCount
	createdIdx := -1
	for i := tailStart - 1; i >= 1; i-- {
		if isWmicCreationDateField(fields[i]) {
			createdIdx = i
			break
		}
	}
	if createdIdx == -1 {
		return WmicProcessCSVFields{}, false
	}

	tail := make([]string, tailCount)
	for i := range tail {
		tail[i] = strings.TrimSpace(fields[tailStart+i])
	}
	return WmicProcessCSVFields{
		CommandLine:    strings.Join(fields[1:createdIdx], ","),
		CreationDate:   strings.TrimSpace(fields[createdIdx]),
		ExecutablePath: strings.TrimSpace(strings.Join(fields[createdIdx+1:tailStart], ",")),
		Tail:           tail,
	}, true
}

// SplitWmicCSVLine splits one wmic /format:csv line on commas while preserving
// commas inside quoted spans. WMIC is not RFC 4180 compliant, so this minimal
// state machine intentionally tolerates unescaped quotes.
func SplitWmicCSVLine(line string) []string {
	var fields []string
	scanWmicCSV(line, false, &fields)
	return fields
}

// scanWmicCSV uses the same quote transitions for framing and field decoding.
// A nil fields pointer tracks quote state without decoding field text.
func scanWmicCSV(line string, inQuote bool, fields *[]string) bool {
	var field strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '"' {
			if !inQuote || i+1 == len(line) || line[i+1] != '"' {
				inQuote = !inQuote
				continue
			}
			i++
		}
		if fields == nil {
			continue
		}
		if c == ',' && !inQuote {
			*fields = append(*fields, field.String())
			field.Reset()
			continue
		}
		field.WriteByte(c)
	}
	if fields != nil {
		*fields = append(*fields, field.String())
	}
	return inQuote
}

func assignWmicRecordFields(columns, fields []string, colIdx, fieldIdx int, out map[string]string) bool {
	if colIdx == len(columns) {
		return fieldIdx == len(fields)
	}
	if fieldIdx >= len(fields) {
		return false
	}
	name := columns[colIdx]
	if isFlexibleWmicColumn(name) {
		remainingCols := len(columns) - colIdx - 1
		maxEnd := len(fields) - remainingCols
		for end := maxEnd; end >= fieldIdx+1; end-- {
			value := strings.Join(fields[fieldIdx:end], ",")
			if !isValidWmicColumnValue(name, value) {
				continue
			}
			out[name] = normalizeWmicColumnValue(name, value)
			if assignWmicRecordFields(columns, fields, colIdx+1, end, out) {
				return true
			}
			delete(out, name)
		}
		return false
	}

	value := fields[fieldIdx]
	if !isValidWmicColumnValue(name, value) {
		return false
	}
	out[name] = normalizeWmicColumnValue(name, value)
	if assignWmicRecordFields(columns, fields, colIdx+1, fieldIdx+1, out) {
		return true
	}
	delete(out, name)
	return false
}

func isFlexibleWmicColumn(name string) bool {
	return name == "CommandLine" || name == "ExecutablePath"
}

func isValidWmicColumnValue(name, value string) bool {
	value = strings.TrimSpace(value)
	switch name {
	case "CreationDate":
		return isWmicCreationDateField(value)
	case "ParentProcessId", "ProcessId", "WorkingSetSize":
		return isUnsignedDecimalWmicField(value)
	default:
		return true
	}
}

func normalizeWmicColumnValue(name, value string) string {
	switch name {
	case "CommandLine":
		return value
	default:
		return strings.TrimSpace(value)
	}
}

func isWmicCreationDateField(s string) bool {
	return wmicCreationDateRE.MatchString(strings.TrimSpace(s))
}

func isUnsignedDecimalWmicField(s string) bool {
	_, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return err == nil
}
