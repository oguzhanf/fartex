import { ApiError } from "./api";

export type SignOutResult = { signedOut: true } | { signedOut: false; message: string };

/**
 * Ask the server to end the session. Only a server that says so counts. When
 * the request fails, the person is still signed in, and the message says so:
 * the session cookie is still valid, so showing the sign-in page would be wrong.
 * A 401 means the session had ended already.
 */
export async function signOut(logout: () => Promise<void>): Promise<SignOutResult> {
  try {
    await logout();
    return { signedOut: true };
  } catch (e) {
    if (e instanceof ApiError && e.status === 401) return { signedOut: true };
    const reason = e instanceof Error && e.message ? ` ${e.message}` : "";
    return {
      signedOut: false,
      message: `Sign-out failed. You are still signed in.${reason} Try again.`,
    };
  }
}

export interface RedeemDeps {
  /** Takes the token out of the address bar. */
  removeFragment: () => void;
  login: (token: string) => Promise<void>;
}

/**
 * Redeem a sign-in token. The token leaves the address bar first, so a failed
 * or slow request cannot leave it in the history, a screen share or a bookmark.
 */
export function redeemToken(token: string, deps: RedeemDeps): Promise<void> {
  deps.removeFragment();
  return deps.login(token);
}
