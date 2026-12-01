package main

// 结果文件：一次任务一个 Excel 工作簿，含“最终筛选结果”“采集结果”“检索说明”三张表。

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/xuri/excelize/v2"
)

func locked(err error) bool {
	return errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33)) || errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

type column struct {
	name  string
	width float64
	value func(*Paper) any
}

func abstractState(p *Paper) string {
	switch {
	case strings.TrimSpace(p.Abstract) == "":
		return "无摘要"
	case p.Full:
		return "完整"
	}
	return "列表节选"
}

func reason(p *Paper) string {
	if p.Reason == "" && !p.Checked {
		return "未筛选"
	}
	return p.Reason
}

var finalColumns = []column{
	{"分数", 7, func(p *Paper) any {
		if p.Scored {
			return p.Score
		}
		return ""
	}},
	{"相关度", 11, func(p *Paper) any { return p.Verdict() }},
	{"判断理由", 40, func(p *Paper) any { return reason(p) }},
	{"题名", 42, func(p *Paper) any { return p.Title }},
	{"作者", 18, func(p *Paper) any { return p.Authors }},
	{"期刊", 20, func(p *Paper) any { return p.Journal }},
	{"年份", 7, func(p *Paper) any { return yearValue(p) }},
	{"关键词", 26, func(p *Paper) any { return p.Keywords }},
	{"摘要", 80, func(p *Paper) any { return p.Abstract }},
	{"摘要状态", 10, func(p *Paper) any { return abstractState(p) }},
	{"检索词", 16, func(p *Paper) any { return p.Query }},
}

var rawColumns = []column{
	{"题名", 42, func(p *Paper) any { return p.Title }},
	{"作者", 18, func(p *Paper) any { return p.Authors }},
	{"期刊", 20, func(p *Paper) any { return p.Journal }},
	{"类型", 7, func(p *Paper) any { return p.Kind }},
	{"发表时间", 17, func(p *Paper) any { return p.Date }},
	{"关键词", 26, func(p *Paper) any { return p.Keywords }},
	{"摘要", 80, func(p *Paper) any { return p.Abstract }},
	{"检索词", 16, func(p *Paper) any { return p.Query }},
	{"来源类别", 12, func(p *Paper) any { return p.Level }},
	{"链接", 30, func(p *Paper) any { return p.Link }},
}

func yearValue(p *Paper) any {
	if y := p.Year(); y > 0 {
		return y
	}
	return ""
}

const (
	ink   = "1E2433"
	navy  = "26355C"
	paper = "F4F1EA"
)

type styles struct{ head, body, wrap, link, high, mid, low, review int }

func newStyles(b *excelize.File) styles {
	border := []excelize.Border{{Type: "bottom", Color: "E3DED3", Style: 1}}
	align := &excelize.Alignment{Vertical: "top"}
	wrap := &excelize.Alignment{Vertical: "top", WrapText: true}
	font := &excelize.Font{Family: "Microsoft YaHei", Size: 10, Color: ink}
	mk := func(s excelize.Style) int { id, _ := b.NewStyle(&s); return id }
	tag := func(color, fill string) int {
		return mk(excelize.Style{Font: &excelize.Font{Family: "Microsoft YaHei", Size: 10, Bold: true, Color: color}, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{fill}}, Alignment: &excelize.Alignment{Vertical: "top", Horizontal: "center"}, Border: border})
	}
	return styles{
		head:   mk(excelize.Style{Font: &excelize.Font{Family: "Microsoft YaHei", Size: 10, Bold: true, Color: "FFFFFF"}, Fill: excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{navy}}, Alignment: &excelize.Alignment{Vertical: "center"}}),
		body:   mk(excelize.Style{Font: font, Alignment: align, Border: border}),
		wrap:   mk(excelize.Style{Font: font, Alignment: wrap, Border: border}),
		link:   mk(excelize.Style{Font: &excelize.Font{Family: "Microsoft YaHei", Size: 10, Color: navy, Underline: "single"}, Alignment: wrap, Border: border}),
		high:   tag("FFFFFF", navy),
		mid:    tag(navy, "DCE3F2"),
		low:    tag("6B6B6B", "EEEEEE"),
		review: tag("A13D1B", "F8E3D9"),
	}
}

func (s styles) verdict(v string) int {
	switch v {
	case "高度相关":
		return s.high
	case "部分相关":
		return s.mid
	case "低相关":
		return s.low
	}
	return s.review
}

func writeSheet(b *excelize.File, sheet string, cols []column, ps []*Paper, st styles) error {
	for i, c := range cols {
		cell, _ := excelize.CoordinatesToCellName(i+1, 1)
		b.SetCellValue(sheet, cell, c.name)
		col, _ := excelize.ColumnNumberToName(i + 1)
		b.SetColWidth(sheet, col, col, c.width)
	}
	last, _ := excelize.ColumnNumberToName(len(cols))
	b.SetCellStyle(sheet, "A1", last+"1", st.head)
	b.SetRowHeight(sheet, 1, 24)
	for r, p := range ps {
		row := r + 2
		for i, c := range cols {
			cell, _ := excelize.CoordinatesToCellName(i+1, row)
			if err := b.SetCellValue(sheet, cell, c.value(p)); err != nil {
				return err
			}
			style := st.body
			switch c.name {
			case "相关度":
				style = st.verdict(p.Verdict())
			case "题名":
				if p.Link != "" {
					b.SetCellHyperLink(sheet, cell, p.Link, "External")
					style = st.link
				} else {
					style = st.wrap
				}
			case "判断理由", "摘要", "关键词", "作者":
				style = st.wrap
			}
			b.SetCellStyle(sheet, cell, cell, style)
		}
		b.SetRowHeight(sheet, row, 60)
	}
	b.SetPanes(sheet, &excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"})
	if len(ps) > 0 {
		b.AutoFilter(sheet, fmt.Sprintf("A1:%s%d", last, len(ps)+1), nil)
	}
	return nil
}

func writeWorkbook(t *Task, collectedOnly bool) error {
	b := excelize.NewFile()
	defer b.Close()
	st := newStyles(b)
	sheets := []string{"最终筛选结果", "采集结果", "检索说明"}
	if collectedOnly {
		sheets = sheets[1:]
	}
	b.SetSheetName("Sheet1", sheets[0])
	for _, s := range sheets[1:] {
		b.NewSheet(s)
	}
	if !collectedOnly {
		if err := writeSheet(b, "最终筛选结果", finalColumns, rank(t.Papers), st); err != nil {
			return err
		}
	}
	if err := writeSheet(b, "采集结果", rawColumns, t.Papers, st); err != nil {
		return err
	}
	writeNotes(b, t, collectedOnly, st)
	b.SetActiveSheet(0)
	tmp, err := os.CreateTemp(filepath.Dir(t.File), ".写入中-*.xlsx")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = b.Write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, t.File)
}

func writeNotes(b *excelize.File, t *Task, collectedOnly bool, st styles) {
	years := "不限"
	switch {
	case t.Plan.Start != 0 && t.Plan.End != 0:
		years = fmt.Sprintf("%d—%d", t.Plan.Start, t.Plan.End)
	case t.Plan.Start != 0:
		years = fmt.Sprintf("%d 年以后", t.Plan.Start)
	case t.Plan.End != 0:
		years = fmt.Sprintf("%d 年以前", t.Plan.End)
	}
	lv := strings.Join(t.Plan.Levels, "、")
	if lv == "" {
		lv = "不限"
	}
	state := "已完成"
	if collectedOnly {
		state = "采集完成，正在筛选"
	}
	sum := t.summary()
	rows := [][2]string{
		{"研究需求", t.Plan.Need},
		{"筛选标准", t.Plan.Criteria},
		{"检索词", strings.Join(t.Plan.Queries, "；")},
		{"发表年份", years},
		{"来源类别", lv},
		{"收录上限", fmt.Sprint(t.Plan.Limit)},
		{"AI 配置", t.Profile.Name + " · " + t.Profile.Model},
		{"状态", state},
		{"收录", fmt.Sprintf("%d 篇", len(t.Papers))},
	}
	if !collectedOnly {
		rows = append(rows, [2]string{"筛选结果", fmt.Sprintf("高度相关 %d，部分相关 %d，低相关 %d，待人工审核 %d", sum.High, sum.Mid, sum.Low, sum.Review)})
	}
	for _, n := range t.Notes {
		rows = append(rows, [2]string{"说明", n})
	}
	rows = append(rows, [2]string{"生成时间", time.Now().Format("2006-01-02 15:04")})
	for i, r := range rows {
		b.SetCellValue("检索说明", fmt.Sprintf("A%d", i+1), r[0])
		b.SetCellValue("检索说明", fmt.Sprintf("B%d", i+1), r[1])
	}
	b.SetColWidth("检索说明", "A", "A", 14)
	b.SetColWidth("检索说明", "B", "B", 90)
	b.SetCellStyle("检索说明", "A1", fmt.Sprintf("A%d", len(rows)), st.head)
	b.SetCellStyle("检索说明", "B1", fmt.Sprintf("B%d", len(rows)), st.wrap)
}
