// The auth gate at app root. Checks GET /auth/status once: a 404 (auth mode
// "none") means no auth UI at all — render the app exactly as before. A
// network failure is not that: a phone on a bad connection gets a "can't
// reach quire" screen that retries, rather than an app that has decided auth
// is off and never shows the login it needs. Otherwise an unauthenticated
// user gets the login screen (passkeys registered) or the first-run "claim
// this quire" flow (none yet).
// Any 401 from the API mid-session re-checks status via the
// "quire:unauthorized" event dispatched in client.ts.
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { WifiOff } from "lucide-react";
import { useEffect, type ReactNode } from "react";
import { api, ApiError } from "../../api/client.ts";
import { LoginScreen, WelcomeScreen } from "./AuthScreens.tsx";

export const AUTH_STATUS_KEY = ["auth", "status"] as const;

/** True when GET /auth/status failed because the server runs without auth
 *  (every /auth/* route 404s in mode "none"); any other failure is not an
 *  answer about auth at all. */
export function isAuthDisabled(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

export function AuthGate({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const status = useQuery({
    queryKey: AUTH_STATUS_KEY,
    queryFn: api.authStatus,
    staleTime: Infinity,
    retry: false,
  });

  useEffect(() => {
    const recheck = () => {
      void queryClient.invalidateQueries({ queryKey: AUTH_STATUS_KEY });
    };
    // Back online after a failed check: ask again rather than wait for a tap.
    const onOnline = () => {
      const state = queryClient.getQueryState(AUTH_STATUS_KEY);
      if (state?.status === "error" && !isAuthDisabled(state.error)) recheck();
    };
    window.addEventListener("quire:unauthorized", recheck);
    window.addEventListener("online", onOnline);
    return () => {
      window.removeEventListener("quire:unauthorized", recheck);
      window.removeEventListener("online", onOnline);
    };
  }, [queryClient]);

  // A login/registration just completed: mark authed and refetch everything
  // (the earlier 401s left error states behind).
  const onAuthed = () => {
    queryClient.setQueryData(AUTH_STATUS_KEY, {
      registered: true,
      authenticated: true,
    });
    void queryClient.invalidateQueries();
  };

  // Only the very first check may blank the app. A later refetch — another
  // component mounting an observer on this key, or the 401 re-check — must
  // keep rendering children: hiding them unmounts whatever triggered the
  // refetch, which settles the query, which remounts it… an infinite loop
  // (this is exactly what made /settings never load).
  if (status.isPending && !status.isFetched) {
    return (
      <div className="flex h-dvh items-center justify-center">
        <span className="font-serif text-xl font-semibold italic text-muted">
          quire
        </span>
      </div>
    );
  }
  // Never got an answer (offline, timed out, server down) and nothing from an
  // earlier check to go on: say so, and offer to try again. Once the app has
  // an answer, a later failed re-check keeps rendering by that answer.
  if (status.isError && !isAuthDisabled(status.error) && !status.data) {
    return (
      <Unreachable
        retrying={status.isFetching}
        onRetry={() => void status.refetch()}
      />
    );
  }
  // 404 = auth disabled → plain app, as does a refetch in flight (error
  // cleared, data not back yet).
  if (status.isError || !status.data || status.data.authenticated) {
    return <>{children}</>;
  }
  return status.data.registered ? (
    <LoginScreen onAuthed={onAuthed} />
  ) : (
    <WelcomeScreen onAuthed={onAuthed} />
  );
}

/** The first auth check failed for want of a connection, not for an answer. */
function Unreachable({
  retrying,
  onRetry,
}: {
  retrying: boolean;
  onRetry: () => void;
}) {
  return (
    <div className="flex h-dvh flex-col items-center justify-center gap-3 px-6 text-center">
      <WifiOff className="size-6 text-muted" aria-hidden="true" />
      <p className="text-sm text-heading">Can't reach quire</p>
      <p className="max-w-xs text-xs text-muted">
        Check the connection; quire will try again when it comes back.
      </p>
      <button
        type="button"
        onClick={onRetry}
        disabled={retrying}
        className="flex h-11 items-center rounded border border-border px-4 text-sm text-body hover:bg-hover disabled:opacity-50"
      >
        {retrying ? "Trying…" : "Try again"}
      </button>
    </div>
  );
}
