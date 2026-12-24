import { afterEach, describe, expect, it } from 'vitest';
import { configureApiContext } from '../../../auth/apiBase';
import {
  companionHref,
  companionIdentifier,
  companionModeParam,
  isCompanionPath,
} from '../companionPath';
import { defaultCompanionMode, planPending } from '../useCompanionMode';

afterEach(() => {
  configureApiContext('/');
});

describe('companion path', () => {
  it('reads the identifier from the daemon path, decoded', () => {
    configureApiContext('/');
    expect(companionIdentifier('/companion/ITV-412')).toBe('ITV-412');
    expect(companionIdentifier('/companion/%2312/')).toBe('#12');
    expect(companionIdentifier('/companion/')).toBe('');
    expect(companionIdentifier('/companion/a/b')).toBe('');
    expect(companionIdentifier('/companion/%E0%A4%A')).toBe('');
    expect(isCompanionPath('/sessions')).toBe(false);
    expect(companionHref('#12', 'review')).toBe('/companion/%2312?mode=review');
  });

  it('works under a hub project basename, never on the hub itself', () => {
    configureApiContext('/hub/p/web/companion/ENG-1');
    expect(companionIdentifier('/hub/p/web/companion/ENG-1')).toBe('ENG-1');
    expect(companionIdentifier('/companion/ENG-1')).toBe('');
    expect(companionHref('ENG-1')).toBe('/hub/p/web/companion/ENG-1');
    configureApiContext('/hub/');
    expect(companionIdentifier('/hub/companion/ENG-1')).toBe('');
  });

  it('reads ?mode= and ignores unknown modes', () => {
    expect(companionModeParam('?mode=run')).toBe('run');
    expect(companionModeParam('?mode=nope')).toBeNull();
    expect(companionModeParam('')).toBeNull();
  });

  it('defaults to Run while live, Review with changes or a PR, else Plan', () => {
    expect(defaultCompanionMode({ live: true, hasChanges: true, hasPR: true })).toBe('run');
    expect(defaultCompanionMode({ live: false, hasChanges: true, hasPR: false })).toBe('review');
    expect(defaultCompanionMode({ live: false, hasChanges: false, hasPR: true })).toBe('review');
    expect(defaultCompanionMode({ live: false, hasChanges: false, hasPR: false })).toBe('plan');
    // A plan waiting on the operator beats an older diff or PR, not a live run.
    expect(
      defaultCompanionMode({ live: false, hasChanges: true, hasPR: true, planPending: true }),
    ).toBe('plan');
    expect(
      defaultCompanionMode({ live: true, hasChanges: true, hasPR: false, planPending: true }),
    ).toBe('run');
    expect(planPending('drafting')).toBe(true);
    expect(planPending('draft')).toBe(true);
    expect(planPending('failed')).toBe(true);
    expect(planPending('approved')).toBe(false);
    expect(planPending('split')).toBe(false);
    expect(planPending(undefined)).toBe(false);
  });
});
