// SPDX-License-Identifier: AGPL-3.0-or-later
import { getRequestConfig } from "next-intl/server";

import messages from "../../messages/en.json";

// The interface ships in English only. No i18n path routing and no request
// state: the prerender and the client read the same catalog.
const catalog = messages as Record<string, unknown>;

export default getRequestConfig(async () => ({ locale: "en", messages: catalog }));
