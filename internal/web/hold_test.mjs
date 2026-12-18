// The hold control: what it shows of the effective hold and where it comes from, and what it offers.
import { load } from './extract.mjs'
const { holdHtml, holdLabel } = load({
  consts: ['esc', 'HOLD_CHOICES'], fns: ['holdLabel', 'holdHtml'], returns: ['holdHtml', 'holdLabel'],
})
const fails = []
const check = (name, ok) => { if (!ok) fails.push(name) }
const options = html => [...html.matchAll(/<option value="([^"]*)"( selected)?>([^<]*)<\/option>/g)].map(m => ({ value: m[1], selected: !!m[2], text: m[3] }))

check('0 is said as off', holdLabel('0') === 'off' && holdLabel('') === 'off' && holdLabel('20m') === '20m')
check('nothing is drawn before the status has a hold', holdHtml(undefined) === '')

const config = holdHtml({ value: '20m', source: 'config', config: '20m' })
check('a hold from the config selects "use the config" and says so', options(config).find(o => o.selected)?.value === '' && config.includes('from the config'))
check('the first choice names the config\'s value', options(config)[0].text.includes('20m'))
check('the choices are off, 10m, 20m, 30m and 60m', options(config).slice(1).map(o => o.value).join() === '0,10m,20m,30m,60m')
check('there is a save button', config.includes('data-hold-save'))

const page = holdHtml({ value: '30m', source: 'ui', config: '0' })
check('a hold set on the page selects its value and says so', options(page).find(o => o.selected)?.value === '30m' && page.includes('set on this page'))
check('the config\'s off is named in the first choice', options(page)[0].text.includes('off'))

const off = holdHtml({ value: '0', source: 'ui', config: '20m' })
check('an off set on the page is not the config choice', options(off).find(o => o.selected)?.value === '0')

const odd = holdHtml({ value: '45m', source: 'ui', config: '0' })
check('a value outside the list is still offered, selected', options(odd).filter(o => o.value === '45m' && o.selected).length === 1)
const oddConfig = holdHtml({ value: '45m', source: 'config', config: '45m' })
check('a config value outside the list adds no choice', options(oddConfig).every(o => o.value !== '45m'))
check('the value is escaped', !holdHtml({ value: '<i>', source: 'ui', config: '<u>' }).match(/<[iu]>/))

if (fails.length) { console.log('FAIL: ' + fails.join('; ')); process.exit(1) }
console.log('PASS')
