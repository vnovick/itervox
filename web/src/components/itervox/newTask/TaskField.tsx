import type { ReactNode } from 'react';

/**
 * A labelled form row for the New task form (#251). The hint and error sit
 * outside the label, so the control's accessible name is the label alone.
 * With htmlFor the label names that control only and the children follow
 * it (a control with buttons of its own, like the composer).
 */
export function TaskField({
  label,
  error,
  hint,
  htmlFor,
  children,
}: {
  label: string;
  error?: string;
  hint?: string;
  htmlFor?: string;
  children: ReactNode;
}) {
  return (
    <div>
      {htmlFor ? (
        <>
          <label htmlFor={htmlFor} className="field-label mb-1.5 block">
            {label}
          </label>
          {children}
        </>
      ) : (
        <label className="block">
          <span className="field-label mb-1.5 block">{label}</span>
          {children}
        </label>
      )}
      {hint && !error && <span className="text-theme-muted mt-1 block text-[11px]">{hint}</span>}
      {error && (
        <span role="alert" className="text-theme-danger-text mt-1 block text-[11px]">
          {error}
        </span>
      )}
    </div>
  );
}
