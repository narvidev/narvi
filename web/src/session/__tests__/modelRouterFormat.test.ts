// modelRouterFormat.test.ts -- what the model router's page says and sends
// (technical plan §50.7; mockups decisions 84 to 86).
import { describe, expect, it } from 'vitest'

import type { ModelRouterReadout, ModelRouterReadoutPickCount } from '@narvi/contracts/rest-dtos'

import {
  changeEffect,
  decidedByLevel,
  draftFrom,
  draftRequest,
  effortsOffered,
  fieldPlace,
  firstDraft,
  labelTally,
  levelRuns,
  mergedPicks,
  notComparable,
  raterChoices,
  raterSays,
  ratingTime,
  readoutSentences,
  reasonGroups,
  refusedField,
  replaySentences,
  unrated,
  withFactors,
  withModel,
  withSuggestedFactors,
  type ReadoutSetting,
  type RouterMode,
} from '../modelRouterFormat'
import { CHOICES, PARAMETERS, readout, replay } from './fixtures/modelRouter'

describe('what a change of the trigger does', () => {
  it.each<[RouterMode, RouterMode, RegExp]>([
    ['shadow', 'enforcing', /^From the next session on, .* a session already started keeps the model it has\.$/],
    ['enforcing', 'shadow', /^At its next turn, every session goes back to the model it would run without the router\.$/],
    ['enforcing', 'off', /^At its next turn, .* The router stops rating sessions/],
    ['shadow', 'off', /^The router stops rating sessions/],
    ['off', 'shadow', /one call each on the deployment’s key, and records what it would have run\.$/],
  ])('%s to %s', (from, to, words) => {
    expect(changeEffect(from, to)).toMatch(words)
  })
})

describe('what each level runs', () => {
  it('gathers neighbours on one model, and says a level with none', () => {
    expect(levelRuns(PARAMETERS)).toEqual([
      { levels: 'XS, S', runs: 'claude-haiku-4-5 at low, high' },
      { levels: 'M', runs: 'claude-sonnet-5 at medium' },
      { levels: 'L', runs: 'claude-opus-5 at high' },
      { levels: 'XL', runs: 'no model: runs as without the router' },
    ])
  })
})

describe('a version as a draft', () => {
  // MUTATION TEST: drop any field from draftFrom or draftRequest and re-run.
  it('sends back the version it started from, unchanged', () => {
    expect(draftRequest(draftFrom(PARAMETERS))).toEqual({ request: { parameters: PARAMETERS, note: null } })
    const uncalibrated = { ...PARAMETERS, calibration: null }
    expect(draftRequest(draftFrom(uncalibrated))).toEqual({ request: { parameters: uncalibrated, note: null } })
  })

  it('starts the first version from nothing but level L and the instruction offered', () => {
    const draft = firstDraft(CHOICES)
    expect([draft.noRatingLevel, draft.instruction, draft.calibrated, draft.raterModel, draft.levels.M.model]).toEqual(['L', CHOICES.defaultInstruction, false, '', ''])
    expect(firstDraft(undefined).instruction).toBe('')
  })

  it('holds back only what is not a number, naming each field as the server does', () => {
    const draft = { ...withFactors(firstDraft(CHOICES), true), limits: { XS: '', S: 'a third', M: '0.25', L: '7' }, maxInputChars: '10.5' }
    draft.factors = { ...draft.factors, XL: ' ' }
    expect(draftRequest(draft)).toEqual({
      problems: [
        { field: 'parameters.thresholds.XS', problem: 'is required' },
        { field: 'parameters.thresholds.S', problem: 'must be a number' },
        { field: 'parameters.calibration.XL', problem: 'is required' },
        { field: 'parameters.rater.maxInputChars', problem: 'must be a whole number' },
      ],
    })
  })

  it('sends what only the server may judge: a limit out of bounds, a model nobody knows', () => {
    const draft = { ...draftFrom(PARAMETERS), limits: { XS: '7', S: '0.3', M: '0.25', L: '0.2' } }
    draft.levels = { ...draft.levels, M: { ...draft.levels.M, model: ' nobody/knows ' } }
    const built = draftRequest(draft)
    expect('request' in built && [built.request.parameters.thresholds.XS, built.request.parameters.levels.M?.model]).toEqual([7, 'nobody/knows'])
  })

  it('leaves a level with no model out, and an empty fallback at none', () => {
    const draft = draftFrom(PARAMETERS)
    draft.levels = { ...draft.levels, XS: { ...draft.levels.XS, model: '' }, M: { ...draft.levels.M, fallback: ' ' } }
    const built = draftRequest(draft)
    if (!('request' in built)) throw new Error('held back')
    expect(Object.keys(built.request.parameters.levels)).toEqual(['S', 'M', 'L'])
    expect(built.request.parameters.levels.M?.fallback).toBeNull()
  })

  it('starts factors at 1, which changes nothing, and keeps the ones typed', () => {
    const draft = firstDraft(CHOICES)
    draft.factors = { ...draft.factors, M: '1.2' }
    expect(withFactors(draft, true).factors).toEqual({ XS: '1', S: '1', M: '1.2', L: '1', XL: '1' })
  })

  const byName = (model: string) => CHOICES.models.find((m) => m.model === model)
  const level = { model: 'anthropic/claude-opus-5', effort: 'high', effortMin: 'medium', effortMax: 'xhigh', fallback: '' }
  it.each([
    ['keeps the efforts the new model serves', 'anthropic/claude-sonnet-5', ['high', 'medium', 'xhigh']],
    ['moves only the end the model does not serve', 'anthropic/claude-haiku-4-5', ['high', 'medium', 'high']],
    ['starts at the model’s default when it does not serve the effort', 'openai/gpt-5.5', ['medium', 'medium', 'medium']],
    ['leaves them alone for a model the choices do not name', 'anthropic/claude-op', ['high', 'medium', 'xhigh']],
  ])('changing a level’s model %s', (_name, model, efforts) => {
    const next = withModel(level, model, byName(model))
    expect([next.effort, next.effortMin, next.effortMax]).toEqual(efforts)
    expect(next.model).toBe(model)
  })

  it('offers an unknown model the effort it holds, and the rater the port’s providers', () => {
    expect(effortsOffered(undefined, 'high')).toEqual(['high'])
    expect(effortsOffered(byName('openai/gpt-5.5'), 'max')).toEqual(['low', 'medium', 'max'])
    expect(effortsOffered(byName('openai/gpt-5.5'), '')).toEqual(['low', 'medium'])
    expect(raterChoices(CHOICES).map((m) => m.model)).toEqual(['anthropic/claude-haiku-4-5', 'anthropic/claude-opus-5', 'anthropic/claude-sonnet-5'])
  })
})

describe('where a refused field’s words go', () => {
  it.each([
    ["parameters.levels.M.effortMax: must not be below the effort, in pi's order: off, low", { field: 'parameters.levels.M.effortMax', problem: "must not be below the effort, in pi's order: off, low" }, { level: 'M', column: 'effortMax' }],
    ['parameters.thresholds.L: must be above 0 and below 1', { field: 'parameters.thresholds.L', problem: 'must be above 0 and below 1' }, { level: 'L', column: 'limit' }],
    ['parameters.calibration.XL: must be above 0 and at most 100', { field: 'parameters.calibration.XL', problem: 'must be above 0 and at most 100' }, { level: 'XL', column: 'factor' }],
    ['parameters.rater.model: must be "provider/model"', { field: 'parameters.rater.model', problem: 'must be "provider/model"' }, { field: 'raterModel' }],
    ['note: must be at most 500 characters', { field: 'note', problem: 'must be at most 500 characters' }, { field: 'note' }],
    // Fields this form does not draw: their words stand alone.
    ['parameters.levels: "XXL" is not a level', { field: 'parameters.levels', problem: '"XXL" is not a level' }, null],
    ['parameters.levels.M.someFutureField: is required', { field: 'parameters.levels.M.someFutureField', problem: 'is required' }, null],
    ['parameters.thresholds.XL: is not one of XS, S, M, L', { field: 'parameters.thresholds.XL', problem: 'is not one of XS, S, M, L' }, null],
  ])('%s', (message, named, place) => {
    expect(refusedField(message)).toEqual(named)
    expect(fieldPlace(named.field)).toEqual(place)
  })

  it('names no field in words that name none', () => {
    expect(refusedField('these parameters are already saved as version rp-655209c4d2a0')).toBeNull()
    expect(refusedField('malformed request body: unexpected EOF')).toBeNull()
  })
})

describe('the readout in sentences', () => {
  const setting = (mode: RouterMode, overrides: Partial<ReadoutSetting> = {}): ReadoutSetting => ({ mode, changedAt: '2026-11-01T10:20:00Z', versionActive: true, ...overrides })
  const RIGHT = 'and it found the right level for 5 of the 8 sessions an administrator labelled.'
  const WRONG = 'When it was wrong, it rated the work too hard 2 times, so a stronger model than needed, and too easy 1 time, so a model that may fall short.'

  // MUTATION TEST: make steady() always true, and re-run -- a window the
  // trigger changed within says that nothing ran on a pick.
  it.each<[string, Partial<ModelRouterReadout>, ReadoutSetting, string, string]>([
    ['in shadow', {}, setting('shadow'), `Had it been deciding, the router would have run 40 of 100 turns on another model, ${RIGHT}`, `${WRONG} The trigger is at shadow: none of this changed what ran.`],
    ['in shadow, never changed', {}, setting('shadow', { changedAt: null }), `Had it been deciding, the router would have run 40 of 100 turns on another model, ${RIGHT}`, `${WRONG} The trigger is at shadow: none of this changed what ran.`],
    ['back to shadow within the window', {}, setting('shadow', { changedAt: '2026-12-10T00:00:00Z' }), `40 of 100 turns ran another model than the router’s pick, ${RIGHT}`, `${WRONG} The trigger changed to shadow within this time, so some of these turns may have run on its pick.`],
    [
      'at enforcing',
      {},
      setting('enforcing'),
      `60 of 100 turns ran on the model the router picked, ${RIGHT}`,
      `${WRONG} The other 40 ran what they would have run without it: their session was decided while the trigger was at shadow, or a person’s own key was added since.`,
    ],
    ['off', {}, setting('off'), `Had it been deciding, the router would have run 40 of 100 turns on another model, ${RIGHT}`, `${WRONG} The trigger is off: nothing more is rated.`],
    [
      'no label yet',
      { labels: { count: 0, byLevel: [] } },
      setting('shadow'),
      'Had it been deciding, the router would have run 40 of 100 turns on another model. Nobody has checked a level yet, so whether it is right is not known.',
      'Label a session from its chip, in the Session view. About 80 labels is a useful start. The trigger is at shadow: none of this changed what ran.',
    ],
    ['never wrong', { labels: { count: 1, byLevel: [{ level: 'M', label: 'M', count: 1 }] }, turns: { withPick: 1, ranPick: 1 } }, setting('enforcing'), '1 of 1 turn ran on the model the router picked, and it found the right level for 1 of the 1 session an administrator labelled.', 'It was wrong on none of them.'],
    ['no turn with a pick', { turns: { withPick: 0, ranPick: 0 } }, setting('shadow'), `No turn has a pick to compare with what it ran yet, ${RIGHT}`, `${WRONG} The trigger is at shadow: none of this changed what ran.`],
    ['no session, the active version', { sessions: { total: 0, undecided: 0, byReason: [] } }, setting('shadow'), 'No session has been decided under this version yet.', 'The next pi session that names no model will be the first.'],
    ['no session, the trigger off', { sessions: { total: 0, undecided: 0, byReason: [] } }, setting('off'), 'No session has been decided under this version yet.', 'The trigger is off: no session is decided.'],
    ['no session, another version', { sessions: { total: 0, undecided: 0, byReason: [] } }, setting('shadow', { versionActive: false }), 'No session has been decided under this version yet.', 'It is not the active version: activate it to have sessions decided under it.'],
  ])('%s', (_name, overrides, at, lead, more) => {
    expect(readoutSentences(readout(overrides), at)).toEqual({ lead, more })
  })
})

describe('the counts behind them', () => {
  it('splits the sessions by whether they were routed, an unknown reason in neither', () => {
    const future = { reason: 'some_future_reason' as 'rated', count: 3 }
    const groups = reasonGroups([...readout().sessions.byReason, future])
    expect([groups.routed.total, groups.notRouted.total, groups.unknown]).toEqual([23, 16, { total: 3, rows: [{ label: 'some_future_reason', count: 3 }] }])
    expect(groups.routed.rows.map((r) => r.label)).toEqual(['rated in time', 'the rating came too late', 'the rating call failed'])
  })

  it('reads a level above the label as too hard, below as too easy', () => {
    expect(labelTally(readout().labels.byLevel)).toEqual({ right: 5, tooHard: 2, tooEasy: 1 })
  })

  it('counts the sessions without a usable rating at the level the version sets', () => {
    expect(unrated(readout())).toBe(3)
    expect(decidedByLevel(readout(), 'L')).toEqual({ XS: 2, S: 4, M: 10, L: 6, XL: 1 })
  })

  it('reads a factor against 1, and says nothing of a level with no label', () => {
    expect([raterSays(0.9, 3), raterSays(1.09, 3), raterSays(0.84, 3), raterSays(1.24, 3), raterSays(0.97, 3), raterSays(1, 0)]).toEqual(['a little too often', 'a little too rarely', 'too often', 'too rarely', 'about right', 'not known: no label'])
  })

  it('gives the calls’ time, or none when no call ended', () => {
    expect(ratingTime(readout().ratings)).toBe('0.64 s for half, under 1.91 s for 95%')
    expect(ratingTime({ ...readout().ratings, latencyMedianMs: null, latencyP95Ms: null })).toBeNull()
  })

  it('saves the version read with its factors replaced, and nothing else', () => {
    const factors = { XS: 1, S: 2, M: 3, L: 4, XL: 5 }
    expect(withSuggestedFactors(PARAMETERS, factors, 9)).toEqual({ parameters: { ...PARAMETERS, calibration: factors }, note: 'factors from 9 labels' })
  })
})

describe('two versions', () => {
  const decided = decidedByLevel(readout(), 'L')

  it('says what the second would have changed, and where the work moves', () => {
    const { lead, more } = replaySentences(replay(), decided)
    expect(lead).toBe('On the same 23 sessions, rp-655209c4d2a0 would have given 5 another level and 6 another model or effort.')
    expect(more).toMatch(/^It sends more work to S and less to M\. Each session is decided again/)
    expect(replaySentences(replay({ levels: decided }), decided).more).toMatch(/^Each session is decided again/)
  })

  it.each([
    ['rater_model', /^Their sessions are rated by two different models/],
    ['instruction', /^Their raters were given different instructions/],
    ['input_cap', /^Their raters were shown a different share of a long request/],
    ['some_future_reason', /^Their raters differ \(some_future_reason\)/],
    [null, /^Their raters differ, so/],
  ])('says why they cannot be compared: %s', (why, words) => {
    expect(notComparable(why as 'instruction')).toMatch(words)
  })

  it('lines up the picks, one apart by its source', () => {
    const at = (source: ModelRouterReadoutPickCount['source'], count: number): ModelRouterReadoutPickCount => ({ model: 'anthropic/claude-sonnet-5', effort: 'high', source, count })
    expect(mergedPicks([at('level', 2), at('fallback', 3)], [at('level', 5)]).map((r) => [r.source, r.decided, r.again])).toEqual([
      ['the level’s model', 2, 5],
      ['the level’s fallback: its model could not be picked', 3, 0],
    ])
  })
})
