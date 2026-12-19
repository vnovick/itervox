// Generic sample data (DEMO-n issues, example.com hosts) for the tests and
// the browser check (scripts/check-webview.mjs): a GET /api/v1/state body
// with someone in every room.

export const SAMPLE_NOW = Date.parse('2026-12-18T12:00:00Z');

/** An ISO time `msAgo` before SAMPLE_NOW. */
export const ago = (msAgo: number, now = SAMPLE_NOW): string => new Date(now - msAgo).toISOString();

export function sampleState(now = SAMPLE_NOW): Record<string, unknown> {
  const run = (over: Record<string, unknown>) => ({
    state: 'In Progress',
    turnCount: 3,
    tokens: 1200,
    inputTokens: 1000,
    outputTokens: 200,
    elapsedMs: 60_000,
    startedAt: ago(60_000, now),
    ...over,
  });
  return {
    generatedAt: ago(0, now),
    counts: { running: 3, retrying: 1, paused: 1 },
    running: [
      run({ identifier: 'DEMO-1', kind: 'worker', backend: 'claude', title: 'Add a dark theme' }),
      run({ identifier: 'DEMO-2', kind: 'reviewer', backend: 'codex', profile: 'reviewer' }),
      run({ identifier: 'DEMO-3', backend: 'claude', workerHost: 'ssh-a.example.com' }),
    ],
    retrying: [
      { identifier: 'DEMO-5', attempt: 2, dueAt: ago(-30_000, now), error: 'exit status 1' },
    ],
    paused: ['DEMO-6'],
    inputRequired: [
      {
        identifier: 'DEMO-4',
        sessionId: 'session-4',
        state: 'input_required',
        context: 'Which of the two formats should stay?',
        queuedAt: ago(90_000, now),
      },
    ],
    history: [
      {
        identifier: 'DEMO-5',
        startedAt: ago(400_000, now),
        finishedAt: ago(300_000, now),
        elapsedMs: 100_000,
        turnCount: 4,
        tokens: 900,
        inputTokens: 800,
        outputTokens: 100,
        status: 'failed',
        kind: 'worker',
        backend: 'codex',
        profileName: 'builder',
      },
    ],
    sshHosts: [{ host: 'ssh-a.example.com' }],
    maxConcurrentAgents: 3,
    maxRetries: 5,
    maxSwitchesPerIssuePerWindow: 0,
    switchWindowHours: 24,
    rateLimits: null,
    defaultBackend: 'claude',
    feedSeq: 40,
  };
}
