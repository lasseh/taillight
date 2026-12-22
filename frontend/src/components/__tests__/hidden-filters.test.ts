import { describe, it, expect } from 'vitest'
import { createSSRApp, h } from 'vue'
import { renderToString } from 'vue/server-renderer'
import HiddenFilters from '../HiddenFilters.vue'

const text = async (filters: Record<string, string>) =>
  (await renderToString(createSSRApp({ render: () => h(HiddenFilters, { filters }) }))).replace(
    /<[^>]*>/g,
    ' ',
  )

describe('HiddenFilters', () => {
  it('names the filters that have no control in the bar, and only those', async () => {
    expect(await text({ severity: '0' })).toContain('severity = emerg')
    expect(await text({ level_exact: 'ERROR', host: 'web01' })).toContain('level = ERROR')
    expect(await text({ host: 'web01', level: 'WARN' })).not.toContain('=')
  })
})
