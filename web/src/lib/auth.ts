// SPDX-License-Identifier: AGPL-3.0-or-later
import { clearAllSessionDrafts } from "@/lib/session-drafts";

const TOKEN_KEY = "kudeta_token";
const COOKIE_MAX_AGE = 7 * 24 * 60 * 60;

export interface CurrentUser {
  id: string;
  name: string;
  username: string;
  email: string;
  avatar: string;
  role: string;
}

export const auth = {
  getToken(): string | null {
    if (typeof window === "undefined") return null;
    return localStorage.getItem(TOKEN_KEY) ?? (process.env.NEXT_PUBLIC_MOCK === "1" ? "mock-demo" : null);
  },

  setToken(token: string): void {
    const previous = localStorage.getItem(TOKEN_KEY);
    if (previous && previous !== token) {
      clearAllSessionDrafts();
    }
    localStorage.setItem(TOKEN_KEY, token);
    // The Next.js middleware reads the mirror cookie server-side.
    document.cookie = `${TOKEN_KEY}=${encodeURIComponent(token)}; path=/; max-age=${COOKIE_MAX_AGE}; SameSite=Lax`;
  },

  clearToken(): void {
    localStorage.removeItem(TOKEN_KEY);
    document.cookie = `${TOKEN_KEY}=; path=/; max-age=0`;
    clearAllSessionDrafts();
  },

  // Display-only: trusts the unverified JWT payload's `sub` and `role` claims.
  getCurrentUser(): CurrentUser | null {
    const token = this.getToken();
    if (!token) return null;
    if (token === "mock-demo") {
      return { id: "1", name: "KUDETA", username: "KUDETA", email: "", avatar: "", role: "admin" };
    }
    try {
      const parts = token.split(".");
      if (parts.length !== 3) return null;
      const payload = JSON.parse(atob(parts[1].replace(/-/g, "+").replace(/_/g, "/"))) as {
        sub?: string;
        role?: string;
      };
      const username = payload.sub ?? "KUDETA";
      return {
        id: username,
        name: username,
        username,
        email: "",
        avatar: "",
        role: payload.role === "admin" ? "admin" : "operator",
      };
    } catch {
      return null;
    }
  },

  isAdmin(): boolean {
    return this.getCurrentUser()?.role === "admin";
  },
};
