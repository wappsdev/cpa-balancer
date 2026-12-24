// The Settings tab draws from CPA's raw config, which anything that writes the plugin's block
// controls, on an origin that holds the management key. Numbers are read as numbers, and what
// reaches HTML is escaped either way.
import { load } from './extract.mjs'

const page = load({
  consts: ['esc', 'WINDOWS', 'timeMax', 'unitOf', 'timeText', 'finalCap'],
  fns: ['timelineHtml', 'axisLabels', 'stepsHtml', 'renderRuler', 'fillForm', 'formSteps'],
  extra: `let accounts = [], defaultSteps = []
    const buckets = { main: [], fable: [] }, drawn = {}
    const $ = id => (drawn[id] ||= { innerHTML: '' })
    const document = { querySelectorAll: () => [], querySelector: () => ({ value: '99' }) }
    const renderAccounts = () => {}, renderDefaultSteps = () => {}, renderChips = () => {}
    const read = () => ({ accounts, defaultSteps, drawn })
    const setSteps = s => { defaultSteps = s }`,
  returns: ['fillForm', 'read', 'setSteps', 'timelineHtml', 'stepsHtml', 'renderRuler'],
})

const fails = []
const check = (name, ok) => { if (!ok) fails.push(name) }
const evil = '"><img src=x onerror=alert(1)>'
const clean = html => !html.includes('<img')

page.fillForm({ accounts: [{ auth_file: 'a.json', reserve: 'custom', reserve_steps: [{ cap: evil, hours: evil }], session_steps: [{ cap: '60', hours: '1' }] }],
  thresholds: { reserve: [{ cap: evil, hours: evil }, { cap: '85', hours: '48' }, { cap: 90 }] }, buckets: {}, anchor: {} })
const { accounts, defaultSteps } = page.read()
const steps = [...defaultSteps, ...accounts[0].reserve_steps, ...accounts[0].session_steps]
check('every step of the form holds numbers', steps.every(s => typeof s.cap === 'number' && typeof s.hours === 'number'))
check('a number written as text is that number', accounts[0].session_steps[0].cap === 60 && defaultSteps.some(s => s.cap === 85 && s.hours === 48))
check('a step without hours ends at the reset, as the plugin reads it', defaultSteps.some(s => s.cap === 90 && s.hours === 0))

// the sinks, given what was not coerced
for (const window of ['week', 'five']) {
  const bad = [{ cap: evil, hours: 1 }, { cap: 50, hours: evil }]
  check(`the ${window} timeline escapes its caps`, clean(page.timelineHtml(bad, window, evil)))
  check(`the ${window} step list escapes its values`, clean(page.stepsHtml(bad, 'default', window, evil, 'final cap')))
}
page.setSteps([{ cap: 50, hours: evil }, { cap: 60, hours: '<img>' }])
page.renderRuler()
check('the ruler escapes its labels', clean(page.read().drawn.ruler.innerHTML) && page.read().drawn.ruler.innerHTML.includes('&lt;img'))

if (fails.length) { console.log('FAIL: ' + fails.join('; ')); process.exit(1) }
console.log('PASS')
