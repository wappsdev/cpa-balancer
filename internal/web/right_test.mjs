// The reset right of an account: a field to enter one, or when it ends.
import { load } from './extract.mjs'
const { rightHtml, fillText } = load({ consts: ['esc', 'time'], fns: ['rel', 'rightHtml', 'fillText'], returns: ['rightHtml', 'fillText'] })
const fails = []
const check = (name, ok) => { if (!ok) fails.push(name) }

const none = rightHtml({ auth_file: 'a"b.json' })
check('without a right there is a time field and a save button for the account', none.includes('type="datetime-local"') && none.includes('data-right-save="a&quot;b.json"'))
check('and nothing to remove', !none.includes('data-right-remove'))

const set = rightHtml({ auth_file: 'a.json', reset_right: new Date(Date.now() + 26.5 * 3600e3).toISOString() })
check('a right says when it ends', set.includes('reset right ends in 1d 2h'))
check('and can be removed', set.includes('data-right-remove="a.json"') && !set.includes('data-right-save'))

const at = '2026-12-24T10:00:00Z'
check('a placement for a right names it', fillText({ resets_at: '2026-12-25T08:00:00Z', room: 54, right: true }, at) === 'fill: reset right ends in 22h with 54% room')
check('a placement for a weekly reset is unchanged', fillText({ resets_at: '2026-12-25T08:00:00Z', room: 54 }, at) === 'fill: resets in 22h with 54% room')

if (fails.length) { console.error('FAILED:\n- ' + fails.join('\n- ')); process.exit(1) }
console.log('right: ok')
