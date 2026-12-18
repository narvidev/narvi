// What remains before a merge (technical plan §21.2, mockups decision 64):
// a pull-request row's line of unmet criteria, its CI chip, and the list a
// refused Merge carries. The criterion and the kind are open enums, so a
// value this bundle does not know must show by its reason, never vanish.
import { describe, expect, it } from 'vitest'

import type { MergeCriterion } from '@narvi/contracts/rest-dtos'

import { prChipData, refusalLines, refusedCriteria, unmetCriteriaLine, unmetCriteriaText, unmetCriterionLabel } from '../decisionInboxFormat'

function entry(criterion: string, kind: string, reason: string, extra: Partial<MergeCriterion> = {}): MergeCriterion {
  return { criterion, kind, subject: null, reason, waived: false, ...extra } as MergeCriterion
}

const R = {
  reviewDecision: "this pull request's review decision could not be confirmed (a degraded GitHub read) -- failing closed rather than trusting an unconfirmed read",
  changesRequested: 'this pull request has changes requested by a reviewer',
  openFinding: 'this pull request has an open, unresolved review finding',
  stale: 'the verdict relied on was produced against an earlier commit',
  buildRunning: 'required check "build" is still running at the current head',
  lintFailed: 'required check "lint" did not pass at the current head',
  ciPending: 'CI is still running at the current head',
  ciFailed: 'CI failed at the current head',
  notAuto: "the verdict's shippable classification is not auto",
  diffTooLarge: "the diff exceeds this repo's auto-approval file-count threshold",
}

// The server's order: the path criteria, then the engine's.
const serverOrder: MergeCriterion[] = [
  entry('review_decision', 'unread', R.reviewDecision),
  entry('changes_requested', 'needs_person', R.changesRequested),
  entry('open_findings', 'review', R.openFinding),
  entry('verdict_current', 'review', R.stale),
  entry('required_check', 'waiting', R.buildRunning, { subject: 'build' }),
  entry('required_check', 'failed', R.lintFailed, { subject: 'lint' }),
  entry('ci', 'waiting', R.ciPending),
  entry('shippable', 'review', R.notAuto),
  entry('diff_size', 'needs_person', R.diffTooLarge),
]

const labels = (line: ReturnType<typeof unmetCriteriaLine>) => line.map((group) => group.map((e) => e.label))

describe('unmetCriteriaLine -- every entry, grouped by kind in a fixed order', () => {
  it('lists every entry: failed, needs a person, from the review, could not be read, waiting; the server order kept within a kind', () => {
    const line = unmetCriteriaLine({ findings: 2, unverifiedAdditions: 0, unmetCriteria: serverOrder })
    expect(labels(line)).toEqual([
      ['required check lint failed'],
      ['changes requested', 'diff over the size limit'],
      ['2 open findings', 'verdict not current', 'not auto-approved'],
      ['review decision not read'],
      ['required check build running', 'CI running'],
    ])
    expect(unmetCriteriaText(line)).toBe(
      'required check lint failed · changes requested, diff over the size limit · 2 open findings, verdict not current, not auto-approved · review decision not read · required check build running, CI running',
    )
  })

  it("carries each entry's own sentence, for its tooltip", () => {
    const line = unmetCriteriaLine({ findings: 2, unverifiedAdditions: 0, unmetCriteria: serverOrder })
    expect(line.flat().map((e) => e.reason).sort()).toEqual(serverOrder.map((e) => e.reason).sort())
    expect(line[0]).toEqual([{ label: 'required check lint failed', reason: R.lintFailed }])
  })

  it('running CI and an open finding list both, the finding first, CI as waiting', () => {
    const line = unmetCriteriaLine({ findings: 1, unverifiedAdditions: 0, unmetCriteria: [entry('open_findings', 'review', R.openFinding), entry('ci', 'waiting', R.ciPending)] })
    expect(unmetCriteriaText(line)).toBe('1 open finding · CI running')
  })

  it('shows a criterion this bundle does not know by its reason, in its kind', () => {
    const line = unmetCriteriaLine({
      findings: 0,
      unverifiedAdditions: 0,
      unmetCriteria: [entry('ci', 'waiting', R.ciPending), entry('unresolved_conversations', 'needs_person', 'a review conversation is still open')],
    })
    expect(labels(line)).toEqual([['a review conversation is still open'], ['CI running']])
  })

  it('shows a kind this bundle does not know by its reason, after the known kinds', () => {
    const line = unmetCriteriaLine({
      findings: 0,
      unverifiedAdditions: 0,
      unmetCriteria: [entry('changes_requested', 'held', 'held by a rule this bundle predates'), entry('ci', 'waiting', R.ciPending)],
    })
    expect(labels(line)).toEqual([['CI running'], ['held by a rule this bundle predates']])
  })

  it('lists the waived entries last, marked accepted', () => {
    const line = unmetCriteriaLine({
      findings: 0,
      unverifiedAdditions: 0,
      unmetCriteria: [entry('ci', 'waiting', R.ciPending), entry('shippable', 'review', R.notAuto, { waived: true }), entry('diff_size', 'needs_person', R.diffTooLarge, { waived: true })],
    })
    expect(labels(line)).toEqual([['CI running'], ['not auto-approved (accepted)', 'diff over the size limit (accepted)']])
  })

  it('is empty on a ready row, on a server that sends no list, and on a null one', () => {
    expect(unmetCriteriaLine({ findings: 0, unverifiedAdditions: 0, unmetCriteria: [] })).toEqual([])
    expect(unmetCriteriaLine({ findings: 0, unverifiedAdditions: 0 })).toEqual([])
    expect(unmetCriteriaLine({ findings: 0, unverifiedAdditions: 0, unmetCriteria: null })).toEqual([])
  })
})

describe('unmetCriterionLabel -- a short label per criterion and kind', () => {
  const rows: [string, MergeCriterion, string][] = [
    ['draft', entry('draft', 'needs_person', 'r'), 'draft'],
    ['sentinel fix', entry('sentinel_fix_follow_up', 'waiting', 'r'), 'sentinel fix, merges itself'],
    ['handoff', entry('handoff', 'needs_person', 'r'), 'handoff'],
    ['release cut', entry('release_cut', 'needs_person', 'r'), 'release cut'],
    ['review decision', entry('review_decision', 'unread', 'r'), 'review decision not read'],
    ['changes requested', entry('changes_requested', 'needs_person', 'r'), 'changes requested'],
    ['not platform-authored', entry('platform_authored', 'needs_person', 'r'), 'not authored by a platform session'],
    ['authorship unread', entry('platform_authored', 'unread', 'r'), 'authorship not read'],
    ['open findings uncounted', entry('open_findings', 'unread', 'r'), 'open findings not counted'],
    ['findings a person decides', entry('could_not_read_findings', 'needs_person', 'r'), 'findings for a person'],
    ['dismissed findings', entry('dismissed_findings', 'needs_person', 'r'), 'dismissed findings'],
    ['needs-human label', entry('needs_human_label', 'needs_person', 'r'), 'needs-human label'],
    ['verdict not current', entry('verdict_current', 'review', 'r'), 'verdict not current'],
    ['verdict freshness unread', entry('verdict_current', 'unread', 'r'), 'verdict freshness not read'],
    ['CI partly read', entry('ci_read', 'unread', 'r'), 'CI partly read'],
    ['requirements unread', entry('required_checks_read', 'unread', 'r'), 'required checks not read'],
    ['required check running', entry('required_check', 'waiting', 'r', { subject: 'build' }), 'required check build running'],
    ['required check failed', entry('required_check', 'failed', 'r', { subject: 'build' }), 'required check build failed'],
    ['required check unconfirmed', entry('required_check', 'unread', 'r', { subject: 'build' }), 'required check build unconfirmed'],
    ['required check with no name', entry('required_check', 'waiting', 'the reason'), 'the reason'],
    ['CI failed', entry('ci', 'failed', 'r'), 'CI failed'],
    ['CI running', entry('ci', 'waiting', 'r'), 'CI running'],
    ['CI no result', entry('ci', 'needs_person', 'r'), 'CI: no result'],
    ['CI not read', entry('ci', 'unread', 'r'), 'CI not read'],
    ['not auto', entry('shippable', 'review', 'r'), 'not auto-approved'],
    ['diff size', entry('diff_size', 'needs_person', 'r'), 'diff over the size limit'],
    ['blast radius', entry('blast_radius_read', 'unread', 'r'), 'sensitive paths not read'],
    ['sensitive path', entry('sensitive_path', 'needs_person', 'r'), 'sensitive path touched'],
    ['unknown criterion', entry('unresolved_conversations', 'needs_person', 'the reason'), 'the reason'],
    ['unknown kind', entry('ci', 'held', 'the reason'), 'the reason'],
  ]
  it.each(rows)('%s', (_name, e, want) => {
    expect(unmetCriterionLabel(e)).toBe(want)
  })

  it('counts the findings a person decides from the row', () => {
    const forPerson = entry('could_not_read_findings', 'needs_person', 'r')
    expect(unmetCriterionLabel(forPerson, { couldNotReadFindings: 1 })).toBe('1 finding for a person')
    expect(unmetCriterionLabel(forPerson, { couldNotReadFindings: 2 })).toBe('2 findings for a person')
    expect(unmetCriterionLabel(forPerson, { couldNotReadFindings: null })).toBe('findings for a person')
  })

  it('counts the dismissed findings a person names from the row', () => {
    const dismissed = entry('dismissed_findings', 'needs_person', 'r')
    const finding = (identityHash: string) => ({ identityHash, filePath: 'a.go', description: 'd', rebuttalText: null, rebuttedBy: null, rebuttedByName: null })
    expect(unmetCriterionLabel(dismissed, { dismissedFindings: [finding('h1')] })).toBe('1 dismissed finding')
    expect(unmetCriterionLabel(dismissed, { dismissedFindings: [finding('h1'), finding('h2')] })).toBe('2 dismissed findings')
    expect(unmetCriterionLabel(dismissed, { dismissedFindings: null })).toBe('dismissed findings')
  })

  it('counts open findings as the gate does: the findings and the unverified additions', () => {
    const findings = entry('open_findings', 'review', R.openFinding)
    expect(unmetCriterionLabel(findings, { findings: 2, unverifiedAdditions: 1 })).toBe('3 open findings')
    expect(unmetCriterionLabel(findings, { findings: 1, unverifiedAdditions: 0 })).toBe('1 open finding')
    expect(unmetCriterionLabel(findings, { findings: 0, unverifiedAdditions: 0 })).toBe('open findings')
    expect(unmetCriterionLabel(findings, { findings: null, unverifiedAdditions: null })).toBe('open findings')
  })
})

describe("prChipData's CI chip follows the ci entry", () => {
  const ciChips = (item: Parameters<typeof prChipData>[0]) => prChipData(item).filter((chip) => chip.text.startsWith('CI'))
  const row = (unmetCriteria: MergeCriterion[] | undefined, ciGreen: boolean | null = false) => ({
    riskLabel: null,
    findings: 0,
    ciGreen,
    hasChangesRequested: false,
    acceptanceId: null,
    unmetCriteria,
  })

  it.each([
    ['running', [entry('ci', 'waiting', R.ciPending)], { tone: 'neutral', text: 'CI running' }],
    ['failed', [entry('ci', 'failed', R.ciFailed)], { tone: 'crit', text: 'CI failed' }],
    ['no result', [entry('ci', 'needs_person', 'CI reported no result at the current head')], { tone: 'warn', text: 'CI: no result' }],
    ['not read', [entry('ci', 'unread', 'CI was not read at the current head')], { tone: 'warn', text: 'CI not read' }],
    ['partly read, no failure confirmed', [entry('ci_read', 'unread', "this pull request's CI status could not be fully read from GitHub")], { tone: 'warn', text: 'CI not read' }],
    ['partly read beside a confirmed failure', [entry('ci_read', 'unread', 'r'), entry('ci', 'failed', R.ciFailed)], { tone: 'crit', text: 'CI failed' }],
  ] as const)('%s', (_name, list, chip) => {
    expect(ciChips(row([...list]))).toEqual([chip])
  })

  it('reads "CI green" when nothing about CI is listed', () => {
    expect(ciChips(row([entry('open_findings', 'review', R.openFinding)], true))).toEqual([{ tone: 'ok', text: 'CI green' }])
  })

  it('falls back to ciGreen with a server that sends no list', () => {
    expect(ciChips(row(undefined, false))).toEqual([{ tone: 'crit', text: 'CI not green' }])
    expect(ciChips(row(undefined, true))).toEqual([{ tone: 'ok', text: 'CI green' }])
    expect(ciChips(row(undefined, null))).toEqual([])
  })

  it('falls back to ciGreen for a CI kind this bundle does not know', () => {
    expect(ciChips(row([entry('ci', 'held', 'r')], false))).toEqual([{ tone: 'crit', text: 'CI not green' }])
  })
})

describe('refusedCriteria and refusalLines -- what a refused Merge lists', () => {
  const error = 'this pull request does not meet the merge criteria: ...'

  it('lists every entry that refused, in the row order, a line each, its sentence', () => {
    expect(refusalLines(refusedCriteria({ error, unmetCriteria: serverOrder }))).toEqual([
      R.lintFailed,
      R.changesRequested,
      R.diffTooLarge,
      R.openFinding,
      R.stale,
      R.notAuto,
      R.reviewDecision,
      R.buildRunning,
      R.ciPending,
    ])
  })

  it('leaves out the waived entries, as the error text does', () => {
    const list = [entry('shippable', 'review', R.notAuto, { waived: true }), entry('ci', 'waiting', R.ciPending)]
    expect(refusalLines(refusedCriteria({ error, unmetCriteria: list }))).toEqual([R.ciPending])
    expect(refusalLines(refusedCriteria({ error, unmetCriteria: [list[0]] }))).toBeNull()
  })

  it('keeps an entry of a criterion or kind this bundle does not know, by its reason', () => {
    const list = [entry('unresolved_conversations', 'held', 'a review conversation is still open')]
    expect(refusalLines(refusedCriteria({ error, unmetCriteria: list }))).toEqual(['a review conversation is still open'])
  })

  it('reads no list from a body without one, an empty one, or one of an unexpected shape', () => {
    expect(refusedCriteria({ error })).toBeNull()
    expect(refusedCriteria({ error, unmetCriteria: [] })).toBeNull()
    expect(refusedCriteria({ error, unmetCriteria: 'ci' })).toBeNull()
    expect(refusedCriteria({ error, unmetCriteria: [entry('ci', 'waiting', R.ciPending), { criterion: 'ci', kind: 'failed' }] })).toBeNull()
    expect(refusedCriteria(undefined)).toBeNull()
    expect(refusedCriteria('conflict')).toBeNull()
    expect(refusalLines(null)).toBeNull()
  })
})
