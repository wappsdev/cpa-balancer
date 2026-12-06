// The "Projects now" card: each project active in the last 5 hours, the account it is served by now,
// and what it took of each account's weekly quota. Account and folder names are made up.
import { load } from './extract.mjs'

const { liveProjectsHtml, weekPointsText } = load({
  consts: ['esc', 'num', 'folderLabel'],
  fns: ['liveProjectsHtml', 'weekPointsText'],
  returns: ['liveProjectsHtml', 'weekPointsText'],
})

const fails = []
const check = (name, ok) => { if (!ok) fails.push(name) }
const name = k => ({ 'w.json': 'wapps', 'g.json': 'gmail' }[k] || k)
const aff = { names: { '-work-alpha': 'alpha', '-work-<b>x</b>': '<b>x</b>"' } }

check('a weekly figure has one decimal and the sign for about', weekPointsText(3.24) === '≈3.2% of the week' && weekPointsText(12) === '≈12.0% of the week')
check('a tiny figure is below a tenth, zero is zero', weekPointsText(0.04) === '<0.1% of the week' && weekPointsText(0) === '≈0.0% of the week')
check('a figure that is not a plain number is a dash, never raw text', weekPointsText(null) === '—' && weekPointsText(undefined) === '—' && weekPointsText('<b>') === '—' && weekPointsText(NaN) === '—' && weekPointsText(-1) === '—')

const rows = [
  { project: '-work-alpha', worktrees: ['feature-a', 'feature-b'], current: 'g.json', current_at: '2026-12-05T10:20:00Z', also: ['w.json'],
    accounts: { 'w.json': { requests: 5, weighted_tokens: 4030000, weekly_points: 20 }, 'g.json': { requests: 2, weighted_tokens: 3000000, weekly_points: null } },
    weekly_points: 20, partial: true },
  { project: '-work-<b>x</b>', current: 'w.json', current_at: '2026-12-05T10:15:00Z',
    accounts: { 'w.json': { requests: 1, weighted_tokens: 1000, weekly_points: 0.04 } }, weekly_points: 0.04 },
]
const html = liveProjectsHtml(rows, name, aff)
check('each project is one row, with its short name and its full folder in the title', html.includes('alpha</span>') && html.includes('title="-work-alpha"') && (html.match(/<tr/g) || []).length === 3)
check('the worktrees are listed under the project', html.includes('feature-a, feature-b'))
check('the current account is shown by its name, with the other accounts of that slot', /Now on[\s\S]*gmail/.test(html) && html.includes('also wapps'))
check('each account shows requests, the weekly figure, or a dash with its tokens when it has none', html.includes('wapps</span> ≈20.0% of the week · 5 req') && html.includes('gmail</span> — · 2 req · 3.0M tok'))
check('the account with the larger figure comes first', html.indexOf('wapps</span> ≈20.0%') < html.indexOf('gmail</span> —'))
check('the total adds the known figures and a partial one says so', html.includes('≈20.0% of the week+') && html.includes('some accounts cannot be priced'))
check('a complete total has no plus', html.includes('<0.1% of the week</td>'))
check('a project that cannot be priced at all shows a dash as its total', liveProjectsHtml([{ project: 'p', current: 'g.json', accounts: { 'g.json': { requests: 1, weighted_tokens: 5, weekly_points: null } }, weekly_points: 0, partial: true }], name, {}).includes('>—</td>'))
check('a project with no current account has a dash', liveProjectsHtml([{ project: 'p', current: '', accounts: {}, weekly_points: 0 }], name, {}).includes('<td class="left">—</td>'))
check('no rows is said in words', liveProjectsHtml([], name, aff).includes('No project') && liveProjectsHtml(undefined, name, aff).includes('No project'))

const evil = liveProjectsHtml(rows, k => `<img src=x onerror="a&b">${k}`, aff)
check('an account name is escaped', !evil.includes('<img') && evil.includes('&lt;img src=x onerror=&quot;a&amp;b&quot;&gt;'))
check('a folder label and a worktree name are escaped', !html.includes('<b>x') && html.includes('&lt;b&gt;x&lt;/b&gt;&quot;') && !liveProjectsHtml([{ project: 'p', worktrees: ['<i>w</i>'], accounts: {}, weekly_points: 0 }], name, {}).includes('<i>'))

if (fails.length) { console.error('FAIL\n' + fails.map(f => ' - ' + f).join('\n')); process.exit(1) }
console.log('live: ok')
