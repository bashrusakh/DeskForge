/* DeskForge account login adapter for the bundled Flutter Web Client.
 * The server owns challenge validation and token issuance. No credentials,
 * challenges or codes are persisted or logged here.
 */
(function (root) {
    "use strict";
    const errorResult = (message) => JSON.stringify({error: message});
    const validSession = (body) => body && body.type === "access_token" &&
        typeof body.access_token === "string" && body.access_token.length > 0 &&
        body.user && typeof body.user === "object" && !Array.isArray(body.user);
    const messages = {
        en: ["Two-factor authentication", "Enter your authenticator or recovery code.", "Verification code", "Verify", "Cancel", "Verification failed. Try another code, or cancel and sign in again.", "Login cancelled.", "Invalid login response."],
        ru: ["Двухфакторная аутентификация", "Введите код аутентификатора или резервный код.", "Код подтверждения", "Подтвердить", "Отмена", "Проверка не удалась. Попробуйте другой код или отмените вход и войдите снова.", "Вход отменён.", "Некорректный ответ авторизации."],
        zh: ["双因素认证", "请输入验证器代码或恢复代码。", "验证码", "确认", "取消", "验证失败。请重试，或取消后重新登录。", "已取消登录。", "登录响应无效。"]
    };
    const labels = () => messages[(root.navigator?.language || "en").split("-")[0]] || messages.en;
    const terminalMessages = {
        en: {blocked: "Too many verification attempts. Wait for the lockout to end and sign in again.", expired: "Verification expired. Cancel and sign in again."},
        ru: {blocked: "Слишком много попыток. Дождитесь окончания блокировки и войдите снова.", expired: "Срок проверки истёк. Отмените вход и войдите снова."},
        zh: {blocked: "验证尝试次数过多。请等待锁定结束后重新登录。", expired: "验证已过期。请取消并重新登录。"}
    };
    class TerminalVerificationError extends Error {}

    // Dependency injection is limited to the UI and transport for regression tests.
    async function completeLogin(raw, apiBase, ask = askForCode, request = root.fetch.bind(root)) {
        const words = labels();
        let body;
        try { body = JSON.parse(raw); } catch (_) { return errorResult(words[7]); }
        if (typeof body?.error === "string" && body.error) return errorResult(body.error);
        if (validSession(body)) return raw;
        if (body?.type !== "email_check" || body.tfa_type !== "tfa_check" ||
            typeof body.secret !== "string" || !/^[a-f0-9]{64}$/.test(body.secret) ||
            body.access_token) return errorResult(words[7]);

        let endpoint;
        try {
            endpoint = new URL(String(apiBase).replace(/\/+$/, "") + "/api/login");
            if (!["http:", "https:"].includes(endpoint.protocol) || endpoint.username || endpoint.password)
                return errorResult(words[7]);
        } catch (_) { return errorResult(words[7]); }

        try {
            const result = await ask(async (code) => {
                const value = code.trim();
                if (!/^(?:[0-9]{6}|[a-fA-F0-9]{32})$/.test(value)) throw new Error(words[5]);
                const controller = new AbortController();
                const timeout = setTimeout(() => controller.abort(), 20000);
                try {
                    const response = await request(endpoint.href, {
                        method: "POST",
                        headers: {"Content-Type": "application/json"},
                        credentials: "omit",
                        cache: "no-store",
                        redirect: "error",
                        signal: controller.signal,
                        body: JSON.stringify({type: "email_code", tfaCode: value, secret: body.secret})
                    });
                    if (!response.ok) {
                        let failure;
                        try { failure = await response.json(); } catch (_) {}
                        const translated = terminalMessages[(root.navigator?.language || "en").split("-")[0]] || terminalMessages.en;
                        if (failure?.mfa_error === "blocked" || failure?.mfa_error === "expired") {
                            throw new TerminalVerificationError(translated[failure.mfa_error]);
                        }
                        throw new Error(words[5]);
                    }
                    const verified = await response.json();
                    if (!validSession(verified)) throw new Error(words[5]);
                    return JSON.stringify(verified);
                } finally { clearTimeout(timeout); }
            }, words);
            if (result === null) return errorResult(words[6]);
            return validSession(JSON.parse(result)) ? result : errorResult(words[7]);
        } catch (error) {
            return errorResult(error instanceof TerminalVerificationError ? error.message : words[5]);
        }
    }

    function askForCode(verify, words) {
        return new Promise((resolve) => {
            const dialog = document.createElement("dialog");
            dialog.className = "deskforge-mfa-dialog";
            dialog.setAttribute("aria-label", words[0]);
            const form = document.createElement("form");
            const title = document.createElement("h2");
            title.textContent = words[0];
            const description = document.createElement("p");
            description.textContent = words[1];
            const label = document.createElement("label");
            label.textContent = words[2];
            const input = document.createElement("input");
            input.type = "text";
            input.autocomplete = "one-time-code";
            input.spellcheck = false;
            input.autocapitalize = "off";
            input.maxLength = 32;
            input.required = true;
            label.append(input);
            const error = document.createElement("p");
            error.setAttribute("role", "alert");
            const actions = document.createElement("div");
            actions.className = "deskforge-mfa-actions";
            const submit = document.createElement("button");
            submit.type = "submit";
            submit.textContent = words[3];
            const cancel = document.createElement("button");
            cancel.type = "button";
            cancel.textContent = words[4];
            actions.append(cancel, submit);
            form.append(title, description, label, error, actions);
            dialog.append(form);
            let busy = false, done = false, terminalFailure = false;
            const finish = (result) => {
                if (done) return;
                done = true;
                input.value = "";
                if (dialog.open) dialog.close();
                dialog.remove();
                resolve(result);
            };
            cancel.addEventListener("click", () => { if (!busy) finish(null); });
            dialog.addEventListener("cancel", (event) => {
                event.preventDefault();
                if (!busy) finish(null);
            });
            dialog.addEventListener("close", () => finish(null));
            form.addEventListener("submit", async (event) => {
                event.preventDefault();
                if (busy || done || terminalFailure) return;
                busy = true;
                const code = input.value;
                input.value = "";
                submit.disabled = cancel.disabled = input.disabled = true;
                error.textContent = "";
                try { finish(await verify(code)); }
                catch (failure) {
                    const terminal = failure instanceof TerminalVerificationError;
                    terminalFailure = terminal;
                    error.textContent = terminal ? failure.message : words[5];
                    busy = false;
                    cancel.disabled = false;
                    submit.disabled = input.disabled = terminal;
                    if (terminal) cancel.focus();
                    else input.focus();
                }
            });
            document.body.append(dialog);
            try { dialog.showModal(); input.focus(); }
            catch (_) { finish(null); }
        });
    }
    root.deskforgeCompleteLogin = completeLogin;
})(typeof window === "undefined" ? globalThis : window);
