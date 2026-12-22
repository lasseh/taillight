import { describe, it, expect } from 'vitest'
import type { AppLogEvent } from '@/types/applog'
import type { SrvlogEvent } from '@/types/srvlog'
import { matchesAppLogFilters, matchesSyslogFilters } from '../live-filters'

const syslog = {
  hostname: 'web1.example.net',
  programname: 'sshd',
  syslogtag: 'sshd[42]:',
  facility: 4,
  severity: 3,
  message: 'Connection timeout for user ola',
} as SrvlogEvent

const applog = {
  service: 'billing',
  component: 'http',
  host: 'app1',
  level: 'ERROR',
  msg: 'Connection timeout',
  attrs: { request_id: 'Abc-123', user: { name: 'ola' } },
} as unknown as AppLogEvent

describe('matchesSyslogFilters', () => {
  it.each<[Record<string, string>, boolean]>([
    [{}, true],
    [{ hostname: 'web1.example.net' }, true],
    [{ hostname: 'WEB1.example.net' }, false],
    [{ hostname: 'web1' }, false],
    [{ hostname: 'WEB*' }, true],
    [{ programname: 'sshd' }, true],
    [{ programname: 'cron' }, false],
    [{ syslogtag: 'sshd[42]:' }, true],
    [{ syslogtag: 'sshd' }, false],
    [{ facility: '4' }, true],
    [{ facility: '5' }, false],
    [{ severity: '3' }, true],
    [{ severity: '4' }, false],
    [{ severity_max: '3' }, true],
    [{ severity_max: '2' }, false],
    [{ search: 'TIMEO' }, true],
    [{ search: 'refused' }, false],
    [{ search: 'timeo', severity: '4' }, false],
    // A time range shows history only.
    [{ from: '2026-01-01T00:00:00Z' }, false],
    [{ to: '2026-01-01T00:00:00Z' }, false],
  ])('%o -> %s', (filters, want) => {
    expect(matchesSyslogFilters(syslog, filters)).toBe(want)
  })
})

describe('matchesAppLogFilters', () => {
  it.each<[Record<string, string>, boolean]>([
    [{}, true],
    [{ service: 'billing' }, true],
    [{ service: 'bill' }, false],
    [{ component: 'http' }, true],
    [{ component: 'db' }, false],
    [{ host: 'app*' }, true],
    [{ host: 'app' }, false],
    [{ level_exact: 'error' }, true],
    [{ level_exact: 'WARN' }, false],
    [{ level: 'WARN' }, true],
    [{ level: 'FATAL' }, false],
    [{ search: 'timeo' }, true],
    [{ search: 'abc-1' }, true],
    [{ search: 'OLA' }, true],
    // The search covers the message and attrs, not the service or host.
    [{ search: 'billing' }, false],
    [{ from: '2026-01-01T00:00:00Z' }, false],
  ])('%o -> %s', (filters, want) => {
    expect(matchesAppLogFilters(applog, filters)).toBe(want)
  })

  it('handles an event without attrs', () => {
    expect(matchesAppLogFilters({ ...applog, attrs: null }, { search: 'abc' })).toBe(false)
  })
})
