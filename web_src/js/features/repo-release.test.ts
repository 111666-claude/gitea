import {datetimeLocalToUnix, guessPreviousReleaseTag, unixToDatetimeLocal} from './repo-release.ts';

test('guessPreviousReleaseTag', () => {
  expect(guessPreviousReleaseTag('v0.9', ['v1.0', 'v1.2', 'v1.4', 'v1.6'])).toBe('');
  expect(guessPreviousReleaseTag('1.3', ['v1.0', 'v1.2', 'v1.4', 'v1.6'])).toBe('v1.2');
  expect(guessPreviousReleaseTag('rel/1.3', ['v1.0', 'v1.2', 'v1.4', 'v1.6'])).toBe('rel/1.2');
  expect(guessPreviousReleaseTag('v1.3', ['rel/1.0', 'rel/1.2', 'rel/1.4', 'rel/1.6'])).toBe('rel/1.2');
  expect(guessPreviousReleaseTag('v2.0', ['v1.0', 'v1.2', 'v1.4', 'v1.6'])).toBe('v1.6');
});

test('datetime-local unix round trip', () => {
  const unix = 1_765_123_200;
  const local = unixToDatetimeLocal(unix);
  expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
  expect(datetimeLocalToUnix(local)).toBe(unix);
  expect(datetimeLocalToUnix('')).toBe(0);
  expect(datetimeLocalToUnix('not-a-date')).toBe(0);
});
