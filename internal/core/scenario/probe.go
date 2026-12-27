package scenario

// Select and inspect in the same JavaScript turn. Do not retain node,
// collection or helper handles between polls on the caller's page.
const cssProbeJS = `(selector, kind, expected) => {
 let nodes
 try { nodes = document.querySelectorAll(selector) } catch { return {n:-1} }
 const n = nodes.length
 if (n !== 1 || kind === 'count') return {n}
 return {n, ...(` + probeJS + `).call(nodes[0], kind, expected)}
}`

// Input operations must not activate unrelated controls. In particular a
// fill never clicks its target and cannot be used as a file upload.
const inputStateJS = `function(op){
 if (op === 'upload') return this.matches('input[type=file]') ? 'ready' : 'invalid'
 if (op === 'select' && this.localName !== 'select') return 'invalid'
 if (op === 'fill') {
   const text = this.localName === 'input' && ['text','email','password','search','url','tel','number'].includes(this.type)
   if (!text && this.localName !== 'textarea' && !this.isContentEditable) return 'invalid'
   if (this.readOnly || this.getAttribute('aria-readonly') === 'true') return 'wait'
 }
 return !this.matches(':disabled,[aria-disabled=true]') &&
   (` + probeJS + `).call(this,'visible','').match ? 'ready' : 'wait'
}`

// Match in the document. The protocol never needs the actual input value,
// page text or full URL in order to explain a mismatch.
const probeJS = `function(kind, expected) {
 const el = this && this.nodeType === 1 ? this : document.body
 const state = (ok, yes, no) => ({match: !!ok, actual: ok ? yes : no})
 if (kind === 'visible' || kind === 'hidden' || kind === 'text' || kind === 'exact_text') {
   const style = el && getComputedStyle(el)
   const visible = !!el && el.isConnected && el.getClientRects().length > 0 &&
     style.visibility !== 'hidden' && style.visibility !== 'collapse' &&
     (!el.checkVisibility || el.checkVisibility({opacityProperty:true,visibilityProperty:true})) &&
     (el.offsetWidth > 0 || el.offsetHeight > 0)
   if (kind === 'visible' || kind === 'hidden' || !visible)
     return {match: kind === 'hidden' ? !visible : visible, actual: visible ? 'visible' : 'hidden'}
 }
 if (kind === 'enabled') return state(el && !el.matches(':disabled,[aria-disabled=true]'), 'enabled','disabled')
 if (kind === 'checked') return state(el && (el.checked || el.getAttribute('aria-checked') === 'true'), 'checked','unchecked')
 let actual
 switch(kind) {
 case 'title': actual = document.title; break
 case 'url': actual = expected.startsWith('/') ? location.pathname : location.href; break
 case 'value': actual = el && el.value; break
 default: actual = el && el.innerText
 }
 if (typeof actual !== 'string') return {match:false, actual:'absent'}
 return {match:kind === 'text' ? actual.includes(expected) : actual === expected,
         actual:kind === 'value' ? 'value redacted' : kind + ' (' + Array.from(actual).length + ' characters)'}
}`
