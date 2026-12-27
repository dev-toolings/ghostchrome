package scenario

import (
	"context"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

// Element is an allowlisted DOM excerpt. Box coordinates are thousandths of
// the viewport. No pixels, text, URL, attribute or form data leave the page.
type Element struct {
	Tag      string `json:"tag"`
	Box      [4]int `json:"box"`
	Disabled bool   `json:"disabled,omitempty"`
	Matched  bool   `json:"matched,omitempty"`
}

type inspector interface {
	inspect(context.Context, string) ([][7]int, error)
}

const layoutJS = `function(selector,...matches){
	const tags=['input','button','textarea','select','a','output','label','iframe','dialog','form']
	const rows=[]
	function add(el, matched) {
		const r=el.getBoundingClientRect()
		const x=v=>Math.round(v*1000/Math.max(1,innerWidth))
		const y=v=>Math.round(v*1000/Math.max(1,innerHeight))
		rows.push([tags.indexOf(el.localName),x(r.left),y(r.top),x(r.width),y(r.height),
			Number(el.matches(':disabled,[aria-disabled=true]')), Number(matched)])
	}
	const targets=new Set(matches)
	if(selector){
		try {
			for(const el of document.querySelectorAll(selector)){
				targets.add(el)
				if(targets.size===4)break
			}
		} catch {}
	}
	for(const el of targets)add(el,true)
	for(const el of document.querySelectorAll(tags.join(','))){
		if(!targets.has(el))add(el,false)
		if(rows.length===8)break
	}
	return rows
}`

func (p *chromePage) inspect(ctx context.Context, selector string) ([][7]int, error) {
	page := p.page.Context(ctx)
	args := []any{cssTarget(selector)}
	if _, _, shadow := shadowTarget(selector); shadow || semantic(selector) {
		args[0] = ""
		els, _ := findChrome(page, selector)
		for _, el := range els {
			if len(args) <= 4 {
				args = append(args, el.Object)
				defer engine.ReleaseElement(el)
			} else {
				engine.ReleaseElement(el)
			}
		}
	}
	out, err := page.Eval(layoutJS, args...)
	if err != nil {
		return nil, err
	}
	var rows [][7]int
	err = out.Value.Unmarshal(&rows)
	return rows, err
}

func (p *wdPage) inspect(ctx context.Context, selector string) ([][7]int, error) {
	var rows [][7]int
	args := []any{cssTarget(selector)}
	if _, _, shadow := shadowTarget(selector); shadow || semantic(selector) {
		args[0] = ""
		els, _ := p.find(ctx, selector)
		for _, el := range els[:min(len(els), 4)] {
			args = append(args, el)
		}
	}
	err := p.script(ctx, "return ("+layoutJS+").apply(null,arguments)", &rows, args...)
	return rows, err
}

func inspectFailure(ctx context.Context, p Page, target string) []Element {
	driver, ok := p.(inspector)
	if !ok || ctx.Err() != nil {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	rows, err := driver.inspect(probe, target)
	if err != nil {
		return nil
	}
	tags := [...]string{"input", "button", "textarea", "select", "a", "output", "label", "iframe", "dialog", "form"}
	var excerpt []Element
	for _, r := range rows[:min(8, len(rows))] {
		tag := "element"
		if r[0] >= 0 && r[0] < len(tags) {
			tag = tags[r[0]]
		}
		rect := [4]int{max(-1000, min(1000, r[1])), max(-1000, min(1000, r[2])), max(0, min(2000, r[3])), max(0, min(2000, r[4]))}
		excerpt = append(excerpt, Element{Tag: tag, Box: rect, Disabled: r[5] == 1, Matched: r[6] == 1})
	}
	return excerpt
}
