// SPDX-License-Identifier: AGPL-3.0-or-later

import type { NextRequest } from "next/server";
import { NextResponse } from "next/server";

const AUTH_PAGES = ["/login", "/setup"];
const HOME = "/function/tasks";
const TOKEN_COOKIE = "kudeta_token";

export function proxy(request: NextRequest) {
  // Mock demo has no login; the client guard also allows every page.
  if (process.env.NEXT_PUBLIC_MOCK === "1") return NextResponse.next();

  const { pathname } = request.nextUrl;
  const hasToken = Boolean(request.cookies.get(TOKEN_COOKIE)?.value);
  const isAuthPage = AUTH_PAGES.some((page) => pathname === page || pathname.startsWith(`${page}/`));

  if (!hasToken && !isAuthPage) return NextResponse.redirect(new URL("/login", request.url));
  if (hasToken && isAuthPage) return NextResponse.redirect(new URL(HOME, request.url));

  return NextResponse.next();
}

export const config = {
  // Exclude internals, API, favicon and static assets served from public/.
  matcher: [
    "/((?!_next/static|_next/image|favicon\\.ico|api/|.*\\.(?:png|jpg|jpeg|gif|webp|svg|ico|woff2?|ttf|otf)$).*)",
  ],
};
