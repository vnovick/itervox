import { useState } from 'react';
import { InputReplyBox } from '../../components/itervox/InputReplyBox';
import { Button } from '../../components/ui/button';
import { FIELD_CLASS } from '../../components/ui/Input';
import { useDismissInput, useProvideInput } from '../../queries/issues';
import { sessionKey, useSendSessionMessage } from '../../queries/sessions';
import type { SessionRow, TmuxStatus } from '../../types/schemas';
import { SessionMessages } from './SessionMessages';
import { ExternalStopHint } from './SessionStopControls';
import { TmuxMissingComposer } from './TmuxNotice';
import { RequireScope } from '../../components/itervox/RequireScope';
import { SteeringChips } from '../../components/itervox/SteeringChips';
import { SuggestedAnswer } from '../../components/itervox/SuggestedAnswer';
import { useInputSuggestion } from '../../hooks/useInputSuggestion';

export interface SessionComposerProps {
  session: SessionRow;
  inlineInput: boolean;
  /** The daemon's tmux status; undefined from a daemon without tmux control. */
  tmux?: TmuxStatus;
}

/** The hint under a hand-started session that cannot be controlled. */
export const TMUX_CONTROL_HINT =
  'Run claude inside tmux and enable sessions.tmux_control to control it from here.';

/**
 * The CLIs whose hand-started sessions tmux control can drive (the
 * daemon's cliPaneKeys); another CLI's session stays read-only even in a
 * tmux pane, so no tmux notice applies.
 */
const TMUX_CONTROL_BACKENDS: ReadonlySet<string> = new Set(['claude', 'codex', 'omp']);

function tmuxCanControl(session: SessionRow): boolean {
  if (session.owner === 'itervox') return session.kind === 'tmux';
  return session.backend === undefined || TMUX_CONTROL_BACKENDS.has(session.backend);
}

/** The tmux hint naming the session's own CLI (claude when unknown). */
function tmuxControlHint(backend: string | undefined): string {
  if (!backend || backend === 'claude') return TMUX_CONTROL_HINT;
  return TMUX_CONTROL_HINT.replace('Run claude', `Run ${backend}`);
}

/**
 * The composer of one session tab that is not controlled through tmux
 * (those use TmuxControls). A hand-started session is read-only; with tmux
 * missing, so is a tmux session, and the composer says how to install it.
 * A session waiting for input takes a reply through the existing
 * provide-input path; a running issue run takes an operator message (live
 * into the turn, or on the next resumed turn).
 */
export function SessionComposer({ session, inlineInput, tmux }: SessionComposerProps) {
  const [draft, setDraft] = useState('');
  const provideInput = useProvideInput();
  const dismissInput = useDismissInput();
  const send = useSendSessionMessage();
  const suggestion = useInputSuggestion(session.identifier);

  const tmuxSession = tmuxCanControl(session);
  if (tmuxSession && tmux && !tmux.available) {
    return <TmuxMissingComposer tmux={tmux} />;
  }
  if (session.owner !== 'itervox') {
    return (
      <div className="space-y-1" data-testid="session-readonly">
        <p className="text-theme-text-secondary text-sm">
          Started outside itervox — read-only.{' '}
          {session.status === 'running'
            ? 'Its CLI is still running.'
            : 'Its CLI is no longer running.'}
        </p>
        {session.status === 'running' && session.inUseReason && (
          <p data-testid="session-running-reason" className="text-theme-muted text-xs">
            {session.inUseReason}
          </p>
        )}
        <ExternalStopHint session={session} />
        {tmux && tmuxSession && (
          <p data-testid="session-tmux-hint" className="text-theme-muted text-xs">
            {tmuxControlHint(session.backend)}
          </p>
        )}
      </div>
    );
  }

  if (session.status === 'input_required') {
    return (
      <div className="space-y-2" data-testid="session-reply">
        {session.inputContext && (
          <p className="text-theme-text text-sm whitespace-pre-wrap">{session.inputContext}</p>
        )}
        <RequireScope
          scope="operator"
          fallback={<p className="text-theme-muted text-xs">Replying needs an operator token.</p>}
        >
          {suggestion && (
            <SuggestedAnswer
              identifier={session.identifier}
              suggestion={suggestion}
              inlineInput={inlineInput}
              sending={provideInput.isPending}
              onSend={() => {
                provideInput.mutate({ identifier: session.identifier, message: suggestion.text });
              }}
              onEdit={() => {
                if (draft.trim() === '') setDraft(suggestion.text);
              }}
            />
          )}
          <InputReplyBox
            identifier={session.identifier}
            inlineInput={inlineInput}
            draft={draft}
            onDraftChange={setDraft}
            provideInputMutation={provideInput}
            dismissInputMutation={dismissInput}
            sending={provideInput.isPending}
            dismissing={dismissInput.isPending}
            onSent={() => {
              setDraft('');
            }}
          />
        </RequireScope>
      </div>
    );
  }

  if (session.status !== 'running') {
    return (
      <p className="text-theme-text-secondary text-sm">Reply received — the agent is resuming.</p>
    );
  }

  const live = session.steering === 'live';
  const label = session.identifier || 'this session';
  const sendMessage = (message: string, onSent?: () => void) => {
    const text = message.trim();
    if (!text) return;
    send.mutate({ id: sessionKey(session), message: text }, { onSuccess: onSent });
  };
  return (
    <div className="space-y-2" data-testid="session-composer">
      <SessionMessages messages={session.messages} />
      {/* #218 — one-click steering phrases */}
      <SteeringChips
        disabled={send.isPending}
        onSend={(message) => {
          sendMessage(message);
        }}
      />
      <textarea
        value={draft}
        onChange={(e) => {
          setDraft(e.target.value);
        }}
        rows={3}
        aria-label={`Message to the agent on ${label}`}
        placeholder="Message the running agent…"
        className={`${FIELD_CLASS} py-2.5`}
      />
      <div className="flex items-center gap-3">
        <Button
          variant="primary"
          size="lg"
          disabled={send.isPending || !draft.trim()}
          onClick={() => {
            sendMessage(draft, () => {
              setDraft('');
            });
          }}
        >
          {send.isPending ? 'Sending…' : 'Send'}
        </Button>
        <span data-testid="session-steering" className="text-theme-muted text-xs">
          {live
            ? 'Delivered into the running turn.'
            : 'Delivered when the current turn ends, by resuming the session.'}
        </span>
      </div>
    </div>
  );
}
