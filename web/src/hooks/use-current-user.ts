// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useEffect, useState } from "react";

import { auth, type CurrentUser } from "@/lib/auth";

// Shown until the token payload has been decoded; the shell must render
// immediately even for a mock/session token without a decodable subject.
const OPERATOR: CurrentUser = {
  id: "1",
  name: "KUDETA",
  username: "kudeta",
  email: "",
  avatar: "",
  role: "operator",
};

export function useCurrentUser(): CurrentUser {
  const [user, setUser] = useState(OPERATOR);

  useEffect(() => {
    const current = auth.getCurrentUser();
    if (current) setUser(current);
  }, []);

  return user;
}
