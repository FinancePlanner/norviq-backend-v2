// Command goals-template writes the empty goals spreadsheet, in every language,
// into a folder:
//
//	go run ./cmd/goals-template -year 2027 internal/features/goalplanning/testdata
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"norviq-api/internal/features/goalplanning"
)

func main() {
	year := flag.Int("year", goalplanning.TemplateYear, "the year in the file")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: goals-template [-year 2027] folder")
		os.Exit(2)
	}
	if err := write(flag.Arg(0), *year); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func write(folder string, year int) error {
	files, err := goalplanning.BlankWorkbooks(year)
	if err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(folder, name), content, 0o644); err != nil { //nolint:gosec // a public file
			return err
		}
	}
	return nil
}
