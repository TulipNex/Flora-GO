package plugins

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// TestCallLoggerSplitsConsoleAndFile memastikan detail INFO hanya masuk file
// dan terminal tetap bersih sampai WARN, tanpa mengubah format ConsoleWriter.
func TestCallLoggerSplitsConsoleAndFile(t *testing.T) {
	var console, file bytes.Buffer
	format := zerolog.ConsoleWriter{NoColor: true, TimeFormat: "15:04:05"}

	consoleWriter := format
	consoleWriter.Out = &console
	fileWriter := format
	fileWriter.Out = &file

	logger := zerolog.New(zerolog.MultiLevelWriter(
		minLevelWriter{min: zerolog.WarnLevel, w: consoleWriter},
		fileWriter,
	)).Level(zerolog.InfoLevel).With().Timestamp().Logger()

	logger.Info().Msg("detail siklus panggilan")
	logger.Warn().Msg("masalah relay")

	if got := console.String(); strings.Contains(got, "detail siklus") {
		t.Fatalf("terminal memuat INFO: %q", got)
	} else if !strings.Contains(got, "masalah relay") {
		t.Fatalf("terminal tidak memuat WARN: %q", got)
	}
	if got := file.String(); !strings.Contains(got, "detail siklus") || !strings.Contains(got, "masalah relay") {
		t.Fatalf("file harus memuat INFO+WARN: %q", got)
	}
}
