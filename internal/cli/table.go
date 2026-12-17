package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"golang.org/x/term"
)

type tableColumn struct {
	Header   string
	Min      int
	Max      int
	Priority int
	Right    bool
	Required bool
	Flex     bool
}

type tableRow struct {
	Cells     []string
	Group     string
	Highlight bool
	Spacer    bool
}

func accountTableLayout(rows []accountRow) ([]tableColumn, bool) {
	base := []tableColumn{
		{Header: "#", Min: 2, Max: 2, Priority: 0, Right: true, Required: true},
		{Header: "", Min: 1, Max: 1, Priority: 0, Required: true},
		{Header: "ACCOUNT", Min: 12, Max: 48, Priority: 1, Required: true, Flex: true},
	}
	for _, row := range rows {
		if row.Plan == "" && row.Usage == nil && !row.locationBlocked() {
			continue
		}
		columns := append([]tableColumn{}, base...)
		columns = append(columns,
			tableColumn{Header: "PLAN", Min: 4, Max: 32, Priority: 2},
			tableColumn{Header: "5H", Min: 4, Max: 5, Priority: 3, Right: true},
			tableColumn{Header: "WEEKLY", Min: 6, Max: 10, Priority: 4, Right: true},
			tableColumn{Header: "GROUP", Min: 12, Max: 24, Priority: 5},
			tableColumn{Header: "5H RESET", Min: 14, Max: 18, Priority: 6},
			tableColumn{Header: "WEEKLY RESET", Min: 14, Max: 20, Priority: 7},
		)
		return columns, true
	}
	return base, false
}

func (a *App) tableWidth() int {
	if a.Width > 0 {
		return a.Width
	}
	if a.StdoutFile != nil {
		if width, _, err := term.GetSize(int(a.StdoutFile.Fd())); err == nil && width > 0 {
			return width
		}
	}
	return 100
}

func (a *App) tableHeight() int {
	if a.Height > 0 {
		return a.Height
	}
	if a.StdoutFile != nil {
		if _, height, err := term.GetSize(int(a.StdoutFile.Fd())); err == nil && height > 0 {
			return height
		}
	}
	return 24
}

func (a *App) renderTable(out io.Writer, width int, columns []tableColumn, rows []tableRow, newline string) {
	a.renderTableRows(out, width, columns, rows, rows, newline)
}

func (a *App) renderTableRows(out io.Writer, width int, columns []tableColumn, widthRows []tableRow, rows []tableRow, newline string) {
	hasCursor := false
	for _, row := range rows {
		if row.Highlight {
			hasCursor = true
			break
		}
	}
	tableWidth := width
	if hasCursor {
		tableWidth -= 2
		if tableWidth < 1 {
			tableWidth = 1
		}
	}
	widths, selected := fitTableColumns(tableWidth, columns, widthRows)
	headerPrefix := ""
	if hasCursor {
		headerPrefix = "  "
	}
	lineWidth := a.writeTableHeader(out, columns, selected, widths, headerPrefix, newline)
	if lineWidth > 0 {
		fmt.Fprint(out, a.dim(strings.Repeat("-", lineWidth))+newline)
	}
	for _, row := range rows {
		if row.Spacer {
			fmt.Fprint(out, newline)
			continue
		}
		if row.Group != "" {
			groupPrefix := ""
			if hasCursor {
				groupPrefix = "  "
			}
			fmt.Fprint(out, groupPrefix+row.Group+newline)
			continue
		}
		rowPrefix := ""
		if hasCursor {
			if row.Highlight {
				rowPrefix = a.green(">") + " "
			} else {
				rowPrefix = "  "
			}
		}
		a.writeTableRow(out, columns, selected, widths, row.Cells, row.Highlight, rowPrefix, newline)
	}
}

func fitTableColumns(width int, columns []tableColumn, rows []tableRow) ([]int, []int) {
	natural := make([]int, len(columns))
	for i, column := range columns {
		natural[i] = visibleWidth(column.Header)
		if natural[i] < column.Min {
			natural[i] = column.Min
		}
		if column.Max > 0 && natural[i] > column.Max {
			natural[i] = column.Max
		}
	}
	for _, row := range rows {
		if row.Group != "" || row.Spacer {
			continue
		}
		for i := range columns {
			if i >= len(row.Cells) {
				continue
			}
			cellWidth := visibleWidth(row.Cells[i])
			if cellWidth > natural[i] {
				natural[i] = cellWidth
			}
			if columns[i].Max > 0 && natural[i] > columns[i].Max {
				natural[i] = columns[i].Max
			}
		}
	}

	chosen := make([]bool, len(columns))
	widths := make([]int, len(columns))
	for i, column := range columns {
		if column.Required {
			chosen[i] = true
			widths[i] = column.Min
			if !column.Flex {
				widths[i] = natural[i]
			}
		}
	}
	optional := make([]int, 0, len(columns))
	for i, column := range columns {
		if !column.Required {
			optional = append(optional, i)
		}
	}
	sort.Slice(optional, func(i, j int) bool {
		return columns[optional[i]].Priority < columns[optional[j]].Priority
	})
	for _, index := range optional {
		trialChosen := append([]bool(nil), chosen...)
		trialWidths := append([]int(nil), widths...)
		trialChosen[index] = true
		trialWidths[index] = natural[index]
		if chosenTotal(trialChosen, trialWidths) <= width {
			chosen = trialChosen
			widths = trialWidths
		}
	}

	flexIndex := -1
	for i, column := range columns {
		if column.Flex {
			flexIndex = i
			break
		}
	}
	if flexIndex >= 0 && flexIndex < len(columns) {
		if total := chosenTotal(chosen, widths); total < width {
			grow := width - total
			if remaining := natural[flexIndex] - widths[flexIndex]; grow > remaining {
				grow = remaining
			}
			if grow > 0 {
				widths[flexIndex] += grow
			}
		} else if total > width {
			over := total - width
			if widths[flexIndex] > over+1 {
				widths[flexIndex] -= over
			} else {
				widths[flexIndex] = 1
			}
		}
	}

	selected := make([]int, 0, len(columns))
	for i := range columns {
		if chosen[i] {
			selected = append(selected, i)
		}
	}
	return widths, selected
}

func chosenTotal(chosen []bool, widths []int) int {
	total := 0
	count := 0
	for i := range chosen {
		if !chosen[i] {
			continue
		}
		if count > 0 {
			total += 2
		}
		total += widths[i]
		count++
	}
	return total
}

func (a *App) writeTableHeader(out io.Writer, columns []tableColumn, selected []int, widths []int, prefix string, newline string) int {
	var builder strings.Builder
	builder.WriteString(prefix)
	for position, index := range selected {
		if position > 0 {
			builder.WriteString("  ")
		}
		cell := columns[index].Header
		cell = truncatePlain(cell, widths[index])
		padding := widths[index] - visibleWidth(cell)
		coloredCell := cell
		if strings.TrimSpace(cell) != "" {
			coloredCell = a.cyan(cell)
		}
		if columns[index].Right {
			if padding > 0 {
				builder.WriteString(strings.Repeat(" ", padding))
			}
			builder.WriteString(coloredCell)
		} else {
			builder.WriteString(coloredCell)
			if padding > 0 {
				builder.WriteString(strings.Repeat(" ", padding))
			}
		}
	}
	line := strings.TrimRight(builder.String(), " ")
	fmt.Fprint(out, line+newline)
	return visibleWidth(line)
}

func (a *App) writeTableRow(out io.Writer, columns []tableColumn, selected []int, widths []int, cells []string, highlight bool, prefix string, newline string) {
	var builder strings.Builder
	builder.WriteString(prefix)
	for position, index := range selected {
		if position > 0 {
			builder.WriteString("  ")
		}
		cell := ""
		if index < len(cells) {
			cell = cells[index]
		}
		cell = truncatePlain(cell, widths[index])
		if highlight {
			if columns[index].Header == "ACCOUNT" {
				cell = a.bold(a.cyan(cell))
			} else if strings.TrimSpace(cell) != "" {
				cell = a.bold(cell)
			}
		}
		padding := widths[index] - visibleWidth(cell)
		if columns[index].Right {
			if padding > 0 {
				builder.WriteString(strings.Repeat(" ", padding))
			}
			builder.WriteString(cell)
		} else {
			builder.WriteString(cell)
			if padding > 0 {
				builder.WriteString(strings.Repeat(" ", padding))
			}
		}
	}
	line := strings.TrimRight(builder.String(), " ")
	fmt.Fprint(out, line+newline)
}

func truncatePlain(value string, width int) string {
	if width <= 0 {
		return ""
	}
	if visibleWidth(value) <= width {
		return value
	}
	runes := []rune(value)
	if len(runes) <= width {
		return value
	}
	if width == 1 {
		return "…"
	}
	return string(runes[:width-1]) + "…"
}
