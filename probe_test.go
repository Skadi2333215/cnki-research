package main

import (
	"os"
	"testing"
	"time"
)

func TestProbeSteps(t *testing.T) {
	if os.Getenv("CNKI_LIVE") == "" {
		t.Skip()
	}
	e, err := openEdge(func(on bool) { t.Log("gate", on) }, func() bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	defer e.close()
	e.navigate(searchURL + "数字劳动")
	_, err = e.waitFor(listReadyJS, 120)
	t.Log("list", err)
	dump := func(tag string) {
		s, _ := evalJS[string](e.ctx, `JSON.stringify({rows:`+linksJS+`.length,dd:document.querySelectorAll('#gridTable dd').length,first:`+linksJS+`[0]?.innerText,css:document.querySelector('dl[groupid=LYBSM] input[text=CSSCI]')?.checked,per:document.querySelector('#perPageDiv .sort-default span')?.innerText,count:document.querySelector('.pagerTitleCell')?.innerText})`)
		t.Log(tag, s)
	}
	dump("start")
	evalJS[bool](e.ctx, "(document.querySelector('dl[groupid=LYBSM] input[text=CSSCI]').click(),true)")
	time.Sleep(5 * time.Second)
	dump("after css")
	s, _ := evalJS[string](e.ctx, `JSON.stringify([...document.querySelectorAll('dl[groupid=LYBSM] input')].map(x=>x.getAttribute('text')+':'+x.checked))+' | '+(document.querySelector('dl[groupid=LYBSM]')?.className)+' | '+(document.querySelector('.search-condition,#searchCondition,.condition')?.innerText||'')`)
	t.Log("group", s)
	evalJS[bool](e.ctx, "(document.querySelector('dl[groupid=LYBSM] input[text=北大核心]')?.click(),true)")
	time.Sleep(5 * time.Second)
	dump("after pku")
	s, _ = evalJS[string](e.ctx, `JSON.stringify([...document.querySelectorAll('dl[groupid=LYBSM] input')].map(x=>x.getAttribute('text')+':'+x.checked))`)
	t.Log("group2", s)
	evalJS[bool](e.ctx, "(document.querySelector('.icon-detail').click(),true)")
	time.Sleep(4 * time.Second)
	evalJS[bool](e.ctx, "(document.querySelector('#perPageDiv .sort-default').click(),true)")
	time.Sleep(time.Second)
	evalJS[bool](e.ctx, "(document.querySelector('#perPageDiv li[data-val=\"50\"] a').click(),true)")
	time.Sleep(5 * time.Second)
	dump("after per50 via open")
	s, _ = evalJS[string](e.ctx, `document.querySelector('#perPageDiv').outerHTML.slice(0,900)`)
	t.Log(s)
}
