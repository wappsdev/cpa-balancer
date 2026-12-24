// The reset right of an account: a field to enter one, or when it ends.
import { load } from './extract.mjs'
const { rightHtml, redrawKeeping, fillText } = load({ consts: ['esc', 'time'], fns: ['rel', 'rightHtml', 'redrawKeeping', 'fillText'], returns: ['rightHtml', 'redrawKeeping', 'fillText'] })
const fails = []
const check = (name, ok) => { if (!ok) fails.push(name) }

const none = rightHtml({ auth_file: 'a"b.json' })
check('without a right there is a time field and a save button for the account', none.includes('type="datetime-local"') && none.includes('data-right-save="a&quot;b.json"'))
check('and nothing to remove', !none.includes('data-right-remove'))

const set = rightHtml({ auth_file: 'a.json', reset_right: new Date(Date.now() + 26.5 * 3600e3).toISOString() })
check('a right says when it ends', set.includes('reset right ends in 1d 2h'))
check('and can be removed', set.includes('data-right-remove="a.json"') && !set.includes('data-right-save'))

// a redraw always happens, and puts the owner's own field back in the place of the new one
const field = (key, value) => ({ dataset: { rightUntil: key }, value, focused: 0, focus() { this.focused++ }, replaceWith(o) { this.replacedBy = o } })
const typed = field('a.json', '2026-12-25T10:59'), empty = field('b.json', '')
const fresh = [field('a.json', ''), field('c.json', '')]
let drawn = null
const box = { querySelectorAll: () => drawn === null ? [typed, empty] : fresh, set innerHTML(html) { drawn = html } }
globalThis.document = { activeElement: typed }
redrawKeeping(box, 'new cards')
check('the cards are drawn anew while a date is being entered', drawn === 'new cards')
check('the field keeps what was typed and the focus', fresh[0].replacedBy === typed && typed.focused === 1)
check('a field with no older one is left as it is', fresh[1].replacedBy === undefined)

const at = '2026-12-24T10:00:00Z'
check('a placement for a right names it', fillText({ resets_at: '2026-12-25T08:00:00Z', room: 54, right: true }, at) === 'fill: reset right ends in 22h with 54% room')
check('a placement for a weekly reset is unchanged', fillText({ resets_at: '2026-12-25T08:00:00Z', room: 54 }, at) === 'fill: resets in 22h with 54% room')

if (fails.length) { console.error('FAILED:\n- ' + fails.join('\n- ')); process.exit(1) }
console.log('right: ok')
