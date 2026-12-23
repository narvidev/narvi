// routerFormat.test.ts -- what the Session view says of the model router's
// decision (technical plan §50.7; mockups decision 87). The rule under test
// first: the chip and the detail never name as run a model that did not run.
import { describe, expect, it } from 'vitest'

import type { ModelRouterThresholds, SessionRoutingDecision, SessionTurn } from '@narvi/contracts/rest-dtos'

import { percent, routerChip, routerDetail, turnNames, type RoutedTurns } from '../routerFormat'
import { modelRouter, routing, turnThat } from './fixtures/routing'

const read = (...turns: SessionTurn[]): RoutedTurns => ({ state: 'answered', turns, truncated: false })
const LIMITS: ModelRouterThresholds | null = modelRouter().versions[0]?.parameters.thresholds ?? null

/** The chip's words as a reader reads them on a wide screen. */
function words(r: SessionRoutingDecision | null | undefined, turns: RoutedTurns): string | null {
  const chip = routerChip(r, turns)
  if (chip === null) return null
  if (chip.kind === 'rating') return 'rating'
  return [chip.head, chip.offPick, chip.model].filter((part) => part !== null).join(' · ')
}

describe('the chip at enforcing names the model only when the last turn sent ran it', () => {
  // MUTATION TEST: read the last turn that carries a record instead of the
  // last one sent, and re-run -- "the router off since" claims the pick.
  it.each<[string, SessionTurn[], string]>([
    ['every turn ran the pick', [turnThat.ranThePick(), turnThat.ranThePick()], 'Routed · M · claude-sonnet-5 medium'],
    ['the pick is the default model, written on the turn as none', [turnThat.ranTheDefaultPick()], 'Routed · M · claude-sonnet-5 medium'],
    ['no turn was sent yet', [], 'Routed · M · claude-sonnet-5 medium'],
    ['the last turn named its own model', [turnThat.ranThePick(), turnThat.ranThePick(), turnThat.namedItsModel()], 'Routed · M · not turn 3'],
    ['the last turn named its own effort', [turnThat.ranThePick(), turnThat.namedItsEffort()], 'Routed · M · not turn 2'],
    ['the trigger went back to shadow', [turnThat.ranThePick(), turnThat.ranInShadow()], 'Routed · M · not turn 2'],
    ['the trigger changed since the decision', [turnThat.decidedBeforeTheTrigger()], 'Routed · M · not turn 1'],
    ["a person's key was added", [turnThat.ranThePick(), turnThat.metAPersonsKey()], 'Routed · M · not turn 2'],
    ['the router off since: the turn records nothing', [turnThat.ranThePick(), turnThat.ranWithTheRouterOff()], 'Routed · M · not turn 2'],
    ['the router off, the turn naming the very pick', [turnThat.namedThePickWithTheRouterOff()], 'Routed · M · claude-sonnet-5 medium'],
    ['a reason this bundle does not know', [turnThat.gaveAReasonNobodyKnows()], 'Routed · M · not turn 1'],
    ['a later turn returned to the pick', [turnThat.namedItsModel(), turnThat.ranThePick()], 'Routed · M · claude-sonnet-5 medium'],
    ['a queued turn has run nothing', [turnThat.ranThePick(), turnThat.isQueued()], 'Routed · M · claude-sonnet-5 medium'],
    ['a turn stopped before it was sent keeps its place', [turnThat.isQueued(), turnThat.namedItsModel()], 'Routed · M · not turn 2'],
  ])('%s', (_name, turns, expected) => {
    expect(words(routing(), read(...turns))).toBe(expected)
  })

  it('names no model while the turns are not read, or when they could not be', () => {
    expect(words(routing(), { state: 'pending' })).toBe('Routed · M')
    expect(words(routing(), { state: 'failed' })).toBe('Routed · M')
  })

  it('gives no number to a turn when older ones are left out of the read', () => {
    expect(words(routing(), { state: 'answered', turns: [turnThat.namedItsModel()], truncated: true })).toBe('Routed · M · not the last turn')
  })
})

describe('the chip otherwise', () => {
  const turns = read(turnThat.ranInShadow())
  it.each<[string, SessionRoutingDecision | null | undefined, string | null]>([
    ['in shadow, what it would run', routing({ mode: 'shadow', level: 'S', pickModel: 'anthropic/claude-haiku-4-5', pickEffort: 'high' }), 'Router (shadow) · S · would run claude-haiku-4-5 high'],
    ["in shadow, the runtime's own default", routing({ mode: 'shadow', source: 'default', pickModel: null, pickEffort: null }), 'Router (shadow) · M · would run the default model'],
    ['a pick at the default level', routing({ mode: 'shadow', pickEffort: null }), 'Router (shadow) · M · would run claude-sonnet-5'],
    ["a gateway's model keeps its provider, or it would read as another model", routing({ mode: 'shadow', pickModel: 'openrouter/anthropic/claude-sonnet-5' }), 'Router (shadow) · M · would run openrouter/anthropic/claude-sonnet-5 medium'],
    ['being rated', routing({ reason: null, level: null, pickModel: null, pickEffort: null, source: null, calibrated: null }), 'rating'],
    ['never considered', null, null],
    ['a read that leaves it out', undefined, null],
    ['not routed', routing({ reason: 'explicit_choice', level: null, pickModel: null, pickEffort: null, source: null, calibrated: null }), null],
    ['a reason this bundle does not know, routed', routing({ mode: 'shadow', reason: 'some_future_reason' as SessionRoutingDecision['reason'] }), 'Router (shadow) · M · would run claude-sonnet-5 medium'],
    ['a trigger this bundle does not know claims nothing', routing({ mode: 'canary' as SessionRoutingDecision['mode'] }), 'Router (canary) · M'],
  ])('%s', (_name, r, expected) => {
    expect(words(r, turns)).toBe(expected)
  })
})

describe('the detail says why this level, and what ran', () => {
  const OFF = 'The router read this session’s first request as a feature or a fix over a few files, with tests.'
  const TAKEN = 'so this session was taken at level L, the level its version sets for that.'
  const unrated = (reason: SessionRoutingDecision['reason'], late = false) => routing({ reason, late, level: 'L', calibrated: null, pickModel: 'anthropic/claude-opus-5', pickEffort: 'high' })

  it.each<[string, SessionRoutingDecision, RoutedTurns, string, string]>([
    ['on the pick', routing(), read(turnThat.ranThePick()), 'Routed at level M', 'The router read this session’s first request as a feature or a fix over a few files, with tests, and runs its turns on claude-sonnet-5 at medium.'],
    ['the turns not read: it picked, and says no more', routing(), { state: 'failed' }, 'Routed at level M', 'The router read this session’s first request as a feature or a fix over a few files, with tests, and picked claude-sonnet-5 at medium.'],
    ['a chosen model', routing(), read(turnThat.ranThePick(), turnThat.ranThePick(), turnThat.namedItsModel()), 'Routed at level M, but not turn 3', `${OFF} Turns 1 and 2 ran on the router’s pick. Turn 3 named its own model and ran it; the next turn that names none returns to the pick.`],
    ['a chosen effort', routing(), read(turnThat.namedItsEffort()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 named its own effort and ran it; the next turn that names none returns to the pick.`],
    ['the trigger back to shadow', routing(), read(turnThat.ranInShadow()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 ran without the pick: the router no longer enforces.`],
    ['the trigger off', routing(), read(turnThat.ranWithTheRouterOff()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 ran without the pick: the router no longer enforces.`],
    ['the trigger changed since', routing(), read(turnThat.decidedBeforeTheTrigger()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 ran without the pick: the trigger changed after this session was decided.`],
    ["a person's key", routing(), read(turnThat.metAPersonsKey()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 ran without the pick: its provider now uses a person’s own key, and the router never spends on one.`],
    ['an unknown reason', routing(), read(turnThat.gaveAReasonNobodyKnows()), 'Routed at level M, but not turn 1', `${OFF} Turn 1 ran without the pick (some_future_reason).`],
    ['the fallback', routing({ source: 'fallback' }), read(turnThat.ranThePick()), 'Routed at level M', `${OFF} That level’s model could not be picked, so it runs on the level’s fallback.`],
    ['the default', routing({ source: 'default' }), read(turnThat.ranTheDefaultPick()), 'Routed at level M', `${OFF} No model could be picked for that level, so it runs the model it would have run without the router.`],
    ['in shadow', routing({ mode: 'shadow' }), read(turnThat.ranInShadow()), 'Level M, in shadow', `${OFF} It only records: every turn ran the model it would have run without it.`],
    ['rated too late', unrated('rating_late', true), read(turnThat.ranThePick()), 'Routed at level L, without a rating', `The rating came after the sandbox was ready, too late to count, ${TAKEN}`],
    ['never rated in time', unrated('rating_late'), read(turnThat.ranThePick()), 'Routed at level L, without a rating', `No rating came in time, ${TAKEN}`],
    ['a call that failed', unrated('rating_failed'), read(turnThat.ranThePick()), 'Routed at level L, without a rating', `The rating call failed, ${TAKEN}`],
    ['not a rating', unrated('rating_invalid'), read(turnThat.ranThePick()), 'Routed at level L, without a rating', `The answer was not a rating, ${TAKEN}`],
    ['no factors', unrated('uncalibrated'), read(turnThat.ranThePick()), 'Routed at level L, without a rating', `This version has no factors yet, ${TAKEN}`],
  ])('%s', (_name, r, turns, title, why) => {
    const detail = routerDetail(r, turns, LIMITS)
    expect(detail.title).toBe(title)
    expect(detail.why).toBe(why)
  })

  const rows = (r: SessionRoutingDecision, turns: RoutedTurns) => routerDetail(r, turns, LIMITS).rows.map((row) => [row.term, ...row.lines])

  it('keeps a turn on the pick apart from one that is not', () => {
    expect(rows(routing(), read(turnThat.ranThePick(), turnThat.ranThePick()))).toEqual([
      ['ran it', 'turns 1 and 2'],
      ['picked', 'anthropic/claude-sonnet-5 at medium, the level’s model'],
    ])
    expect(rows(routing(), read(turnThat.ranThePick(), turnThat.namedItsModel(), turnThat.ranInShadow(), turnThat.ranThePick()))).toEqual([
      ['turns 1 and 4', 'anthropic/claude-sonnet-5 at medium, the pick'],
      ['turn 2', 'anthropic/claude-opus-5 at high, chosen'],
      ['turn 3', 'anthropic/claude-haiku-4-5, without the pick'],
    ])
    expect(rows(routing(), read(turnThat.ranInShadow()))).toEqual([
      ['picked', 'anthropic/claude-sonnet-5 at medium, the level’s model'],
      ['turn 1', 'anthropic/claude-haiku-4-5, without the pick'],
    ])
  })

  it('says what ran instead in shadow, one line per model', () => {
    expect(rows(routing({ mode: 'shadow', source: 'fallback' }), read(turnThat.ranInShadow(), turnThat.ranInShadow(), turnThat.namedItsModel()))).toEqual([
      ['would run', 'anthropic/claude-sonnet-5 at medium, the level’s fallback'],
      ['ran', 'anthropic/claude-haiku-4-5, turns 1 and 2', 'anthropic/claude-opus-5 at high, turn 3'],
    ])
  })

  it('says when no turn was sent, and when the turns were not read', () => {
    const ran = (turns: RoutedTurns) => rows(routing(), turns)[0]
    expect(ran(read())).toEqual(['ran it', 'no turn yet'])
    expect(ran({ state: 'pending' })).toEqual(['ran it', 'reading this session’s turns'])
    expect(ran({ state: 'failed' })).toEqual(['ran it', 'couldn’t read this session’s turns'])
  })
})

describe('the chances, and the limit they were read against', () => {
  const harder = (r: SessionRoutingDecision, limits: ModelRouterThresholds | null = LIMITS) => routerDetail(r, read(), limits).harder

  it('gives the five chances, the level taken marked', () => {
    const { chances } = routerDetail(routing({ calibrated: { XS: 0.004, S: 0.2, M: 0.68, L: 0.096, XL: 0.02 } }), read(), LIMITS)
    expect(chances?.map((c) => `${c.level} ${c.words}${c.on ? ' *' : ''}`)).toEqual(['XS <1%', 'S 20%', 'M 68% *', 'L 10%', 'XL 2%'])
  })

  it('says how likely harder work is, against the limit as the version sets it', () => {
    expect(harder(routing())).toBe('11% chance that it is harder than M. This version stops at M when that is 25.5% or less.')
    expect(harder(routing(), null)).toBe('11% chance that it is harder than M.')
    expect(harder(routing({ level: 'XL' }))).toBe('No lower level was sure enough.')
  })

  it('draws no chance without a usable rating', () => {
    const detail = routerDetail(routing({ reason: 'rating_failed', calibrated: null }), read(), LIMITS)
    expect([detail.chances, detail.harder]).toEqual([null, null])
  })

  it('never rounds a chance to a 0 or a 100 that is not one', () => {
    expect([0, 0.001, 0.005, 0.5, 0.996, 1].map(percent)).toEqual(['0%', '<1%', '1%', '50%', '>99%', '100%'])
  })
})

describe('turns by their place', () => {
  it.each<[(number | null)[], string]>([
    [[1], 'turn 1'],
    [[1, 2], 'turns 1 and 2'],
    [[1, 2, 3], 'turns 1, 2 and 3'],
    [[1, 2, 3, 4, 5], 'turns 1 to 5'],
    [[1, 2, 3, 4, 5, 7], 'turns 1 to 5 and 7'],
    [[1, 3, 5, 7, 9, 11, 13], '7 turns'],
    [[null, null], '2 turns'],
    [[null], '1 turn'],
  ])('%j reads "%s"', (ranks, expected) => {
    expect(turnNames(ranks)).toBe(expected)
  })
})
