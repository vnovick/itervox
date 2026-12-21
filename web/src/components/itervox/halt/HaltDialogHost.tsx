import { lazy, Suspense } from 'react';
import { useUIStore } from '../../../store/uiStore';

// #375 — the halt confirm, mounted once inside the app: the LiveOps strip's
// and the phone view's "Halt all agents" button and the command palette's
// action all open it through uiStore (setHaltDialog), from any page. The
// dialog itself loads on first open.
const HaltDialog = lazy(() => import('./HaltDialog'));

export function HaltDialogHost() {
  const dialog = useUIStore((s) => s.haltDialog);
  const setDialog = useUIStore((s) => s.setHaltDialog);
  if (!dialog) return null;
  return (
    <Suspense fallback={null}>
      <HaltDialog
        context={dialog.context}
        onClose={() => {
          setDialog(null);
        }}
      />
    </Suspense>
  );
}
