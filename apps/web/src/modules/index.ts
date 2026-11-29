// SPDX-License-Identifier: AGPL-3.0-only

import type { ModuleDef } from "@/kernel/module";
import { errors } from "./errors";
import { observe } from "./observe";
import { security } from "./security";
import { uptime } from "./uptime";

/** Every product module, in product switcher order. Adding a module is one line here. */
export const modules: ModuleDef[] = [errors, observe, security, uptime];
