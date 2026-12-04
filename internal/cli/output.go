package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/swipt-automation/swipt/internal/proto"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var spinnerFrames = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func isTTY(file *os.File) bool {
	return term.IsTerminal(int(file.Fd()))
}

func styleStream(file *os.File, code string, text string) string {
	if !isTTY(file) || os.Getenv("NO_COLOR") != "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func quoteJSON(text string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, r := range text {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func printData(data []byte) {
	_, _ = os.Stdout.Write(data)
	if isTTY(os.Stdout) && len(data) > 0 && data[len(data)-1] != '\n' {
		_, _ = io.WriteString(os.Stdout, "\n")
	}
}

func columns(rows [][]string) string {
	var widths []int
	for _, row := range rows {
		for index, cell := range row {
			w := lipgloss.Width(cell)
			if index >= len(widths) {
				widths = append(widths, w)
			} else if w > widths[index] {
				widths[index] = w
			}
		}
	}
	lines := make([]string, len(rows))
	for rowIndex, row := range rows {
		var line strings.Builder
		for index, cell := range row {
			line.WriteString(cell)
			if index < len(row)-1 {
				pad := widths[index] + 2 - lipgloss.Width(cell)
				if pad > 0 {
					line.WriteString(strings.Repeat(" ", pad))
				}
			}
		}
		lines[rowIndex] = strings.TrimRight(line.String(), " ")
	}
	return strings.Join(lines, "\n")
}

func step[Result any](label string, transient bool, run func(update func(string)) (Result, error)) (Result, error) {
	if !isTTY(os.Stderr) {
		fmt.Fprintln(os.Stderr, label)
		return run(func(string) {})
	}
	started := time.Now()
	elapsed := func() string {
		seconds := int(time.Since(started) / time.Second)
		if seconds > 0 {
			return styleStream(os.Stderr, "2", fmt.Sprintf(" %ds", seconds))
		}
		return ""
	}
	draw := func(line string) {
		_, _ = io.WriteString(os.Stderr, "\r\x1b[?7l\x1b[2K"+line+"\x1b[?7h")
	}
	var access sync.Mutex
	var detail string
	frame := 0
	render := func() {
		access.Lock()
		currentDetail := detail
		access.Unlock()
		frame = (frame + 1) % len(spinnerFrames)
		suffix := ""
		if currentDetail != "" {
			suffix = styleStream(os.Stderr, "2", "  "+currentDetail)
		}
		draw(styleStream(os.Stderr, "36", string(spinnerFrames[frame])) + " " + label + suffix + elapsed())
	}
	_, _ = io.WriteString(os.Stderr, "\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(os.Stderr, "\x1b[?25h")
	}()
	render()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				render()
			}
		}
	}()
	result, err := run(func(text string) {
		access.Lock()
		detail = text
		access.Unlock()
	})
	close(stop)
	<-done
	if err != nil {
		draw(styleStream(os.Stderr, "31", "✖") + " " + label + elapsed() + "\n")
		return result, err
	}
	if transient {
		draw("")
	} else {
		draw(styleStream(os.Stderr, "32", "✔") + " " + label + elapsed() + "\n")
	}
	return result, nil
}

func stepVoid(label string, transient bool, run func(update func(string)) error) error {
	_, err := step(label, transient, func(update func(string)) (struct{}, error) {
		return struct{}{}, run(update)
	})
	return err
}

func timeOf(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Unix(0, 0).Local()
	}
	return ts.AsTime().Local()
}

func clockTime(ts *timestamppb.Timestamp) string {
	at := timeOf(ts)
	return fmt.Sprintf("%02d:%02d:%02d.%03d", at.Hour(), at.Minute(), at.Second(), at.Nanosecond()/1_000_000)
}

func dateTime(ts *timestamppb.Timestamp) string {
	at := timeOf(ts)
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", at.Year(), int(at.Month()), at.Day(), at.Hour(), at.Minute(), at.Second())
}

func levelName(level proto.LogLevel) string {
	switch level {
	case proto.LogLevel_LOG_LEVEL_DEBUG:
		return "debug"
	case proto.LogLevel_LOG_LEVEL_WARN:
		return "warn"
	case proto.LogLevel_LOG_LEVEL_ERROR:
		return "error"
	default:
		return "info"
	}
}

func failureText(failure *proto.ScriptError) string {
	if failure == nil {
		return ""
	}
	lines := make([]string, 0, 1+len(failure.Stack))
	lines = append(lines, failure.Name+": "+failure.Message)
	for _, frame := range failure.Stack {
		position := fmt.Sprintf("%s:%d:%d", frame.File, frame.Line, frame.Column)
		if frame.Function != "" {
			position = frame.Function + " (" + position + ")"
		}
		lines = append(lines, "    at "+position)
	}
	return strings.Join(lines, "\n")
}

func printScriptError(failure *proto.ScriptError) error {
	fmt.Fprintln(os.Stderr, tr("error", vars{"message": failureText(failure)}))
	return falseResult{}
}

func printLog(entry *proto.LogEntry, toStdout bool) {
	if entry == nil {
		entry = &proto.LogEntry{}
	}
	message := entry.Message
	if entry.Tag != "" {
		message = entry.Tag + ": " + entry.Message
	}
	target := os.Stderr
	if toStdout {
		target = os.Stdout
	}
	fmt.Fprintln(target, clockTime(entry.Time), strings.ToUpper(levelName(entry.Level)), message)
}

func serviceEnabledText(enabled bool) string {
	if enabled {
		return t("output.serviceStatus.turnedOn")
	}
	return t("output.serviceStatus.turnedOff")
}

func serviceStatusText(status proto.ServiceStatus) string {
	switch status {
	case proto.ServiceStatus_SERVICE_STATUS_STARTING:
		return t("output.serviceStatus.starting")
	case proto.ServiceStatus_SERVICE_STATUS_RUNNING:
		return t("output.serviceStatus.running")
	case proto.ServiceStatus_SERVICE_STATUS_FAILED:
		return t("output.serviceStatus.failed")
	default:
		return t("output.serviceStatus.stopped")
	}
}

func serviceText(state *proto.ServiceState) string {
	enabled := serviceEnabledText(state.GetEnabled())
	status := serviceStatusText(state.GetStatus())
	var text string
	if state != nil && state.Since != nil {
		text = tr("output.serviceSince", vars{
			"enabled": enabled,
			"status":  status,
			"time":    clockTime(state.Since),
		})
	} else {
		text = tr("output.service", vars{
			"enabled": enabled,
			"status":  status,
		})
	}
	if state != nil && state.Error != nil {
		text += ": " + failureText(state.Error)
	}
	return text
}
