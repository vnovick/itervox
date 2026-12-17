import { Link } from 'react-router';
import { PixelAgent } from '../../../components/itervox/pixel/PixelAgent';
import { CREW_STATES, VISOR } from '../../../components/itervox/pixel/sprite';
import type { CrewMember } from './crewBio';

const TEMP_SEEDS = ['TEMP-1', 'TEMP-2', 'TEMP-3'];

function Portrait({ m }: { m: CrewMember }) {
  const visor = VISOR[m.backend] ?? '#9db7ff';
  const busy = m.now.state !== 'idle';
  return (
    <div
      className="relative flex h-[148px] w-[132px] shrink-0 items-end justify-center overflow-hidden rounded-2xl"
      style={{
        background: `radial-gradient(circle at 50% 85%, ${visor}33, transparent 62%), linear-gradient(180deg, #0b1024, #05060f)`,
        boxShadow: `inset 0 0 0 1px ${visor}66, 0 0 18px ${visor}22`,
      }}
    >
      <div
        aria-hidden
        className="absolute inset-0 opacity-25"
        style={{
          backgroundImage: `linear-gradient(${visor}33 1px, transparent 1px), linear-gradient(90deg, ${visor}33 1px, transparent 1px)`,
          backgroundSize: '12px 12px',
        }}
      />
      {m.temps ? (
        <div className="relative mb-3 flex items-end gap-0.5">
          {TEMP_SEEDS.map((seed) => (
            <PixelAgent
              key={seed}
              profile="default"
              backend={m.backend}
              identifier={seed}
              state="idle"
              bubble={false}
              scale={2}
            />
          ))}
        </div>
      ) : (
        <div className={`relative mb-2 ${busy ? '' : 'opacity-80'}`}>
          <PixelAgent
            profile={m.profile}
            backend={m.backend}
            state={m.now.state}
            bubble={busy}
            scale={4}
          />
        </div>
      )}
    </div>
  );
}

export function CrewCard({ m }: { m: CrewMember }) {
  const visor = VISOR[m.backend] ?? '#9db7ff';
  const status =
    m.now.state === 'idle'
      ? m.enabled
        ? 'Off shift'
        : 'Off the roster'
      : `${CREW_STATES[m.now.state].label}${m.now.identifier ? ` · ${m.now.identifier}` : ''}${
          m.now.busy > 1 ? ` · +${String(m.now.busy - 1)} more` : ''
        }`;
  return (
    <article
      className={`glass-panel flex min-w-0 flex-col gap-4 rounded-[22px] p-4 sm:flex-row ${m.enabled ? '' : 'opacity-60'}`}
      aria-label={`${m.name}, ${status}`}
      data-testid="crew-card"
    >
      <Portrait m={m} />
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <h3 className="text-theme-text text-lg leading-tight font-semibold">{m.name}</h3>
          {m.name !== m.profile && !m.temps && (
            <span className="text-theme-muted font-mono text-xs">{m.profile}</span>
          )}
          <span
            className="rounded-full px-2 py-0.5 font-mono text-[11px]"
            style={{ color: visor, boxShadow: `inset 0 0 0 1px ${visor}66` }}
          >
            {m.backend}
          </span>
        </div>
        <p className="text-theme-text-secondary flex items-center gap-1.5 text-xs">
          <span
            aria-hidden
            className="inline-block h-1.5 w-1.5 rounded-full"
            style={{ background: m.now.state === 'idle' ? '#64748b' : '#4ade80' }}
          />
          {status}
        </p>
        {m.bio ? (
          <p className="text-theme-text-secondary text-sm leading-relaxed">{m.bio}</p>
        ) : (
          <p className="text-theme-muted text-sm italic">
            No bio yet: the first paragraph of this profile&apos;s SOUL.md shows here.
          </p>
        )}
        {m.actions.length > 0 && (
          <p className="text-theme-muted text-xs">
            Can: <span className="text-theme-text-secondary">{m.actions.join(', ')}</span>
          </p>
        )}
        {m.record.length > 0 ? (
          <dl className="mt-1 flex flex-wrap gap-x-5 gap-y-1">
            {m.record.map((r) => (
              <div key={r.label} className="flex flex-col">
                <dt className="text-theme-muted text-[11px] tracking-wide uppercase">{r.label}</dt>
                <dd className="text-theme-text font-mono text-sm">{r.value}</dd>
              </div>
            ))}
          </dl>
        ) : (
          <p className="text-theme-muted text-xs">No runs in the last 7 days.</p>
        )}
        {!m.temps && (
          <Link
            to={`/agents?editProfile=${encodeURIComponent(m.profile)}#profile-${m.profile}`}
            className="text-theme-accent-text mt-auto self-start text-xs underline underline-offset-2"
          >
            Edit profile
          </Link>
        )}
      </div>
    </article>
  );
}
