/**
 * @file The shapes of the JSON the admin API sends to the web UI, and the small objects the UI passes around.
 *
 * This file holds comments only. It lives outside the embedded static directory on purpose, so it adds nothing
 * to the binary or to the pages. The JSDoc blocks in `internal/httpapi/web/static/*.js` refer to these names;
 * to add a new one, write a `@typedef` here (`tools/web/eslint.config.mjs` reads every `@typedef` name from this file by itself).
 */

/**
 * Where an endpoint sends its messages. The keys depend on the service: Telegram uses `chat_id` (and the
 * optional `parse_mode`, `thread_id`, `disable_web_page_preview`), WhatsApp uses `to`.
 *
 * @typedef {object} EndpointDestination
 * @property {string} [chat_id] - Telegram chat number or `@name`.
 * @property {string} [to] - WhatsApp phone number or group id.
 * @property {string} [parse_mode] - Telegram message style, such as `HTML`.
 * @property {number} [thread_id] - Telegram topic number.
 * @property {boolean} [disable_web_page_preview] - True to hide link previews.
 */

/**
 * How a sender proves it may post to an endpoint.
 *
 * @typedef {object} EndpointAuth
 * @property {'bearer'|'basic'|'header'} mode - The kind of secret.
 * @property {string} [username] - The user name, for `basic`.
 * @property {string} [header_name] - The header that carries the secret, for `header`.
 */

/**
 * A short summary of an endpoint's last 24 hours, sent with the list of endpoints.
 *
 * @typedef {object} EndpointStats
 * @property {string|null} last_request_at - When the last alert arrived, or null if none did.
 * @property {number} delivered_24h - Messages delivered in the last 24 hours.
 * @property {number} dead_24h - Messages that failed for good in the last 24 hours.
 * @property {number} pending - Messages still waiting to be sent.
 * @property {string} last_delivery_status - The status of the newest message, or an empty string.
 */

/**
 * One problem or hint found in a message text or a rule.
 *
 * @typedef {object} Warning
 * @property {string} code - A short machine name, for example `unknown_label`.
 * @property {string} message - A plain-language sentence for the person.
 * @property {number} [line] - The line of the text where it was found, counting from 1.
 * @property {number} [column] - The column, counting from 1.
 * @property {string} [key] - The label, annotation or tag name involved.
 * @property {string} [suggest] - A name that probably was meant.
 */

/**
 * An endpoint: the address that Grafana or Alertmanager sends alerts to.
 *
 * @typedef {object} Endpoint
 * @property {string} id - The endpoint id.
 * @property {string} name - The name the person gave it.
 * @property {'auto'|'grafana'|'alertmanager'} source - Which sender it expects.
 * @property {string} service - The destination service, `telegram` or `whatsapp`.
 * @property {string} url - The full webhook address.
 * @property {string} connection_id - The Telegram bot it uses, or an empty string.
 * @property {EndpointDestination} destination - Where messages go.
 * @property {string} template - The message text template, empty for the standard one.
 * @property {boolean} enabled - False while the endpoint is paused.
 * @property {EndpointAuth} auth - How senders must prove themselves.
 * @property {string} secret_hint - The last characters of the secret.
 * @property {string|null} previous_secret_expires_at - When an old secret stops working, or null.
 * @property {number} repeat_suppress_seconds - How long identical alerts are skipped, 0 for never.
 * @property {string} timezone - A time zone name, empty for the server's.
 * @property {Object<string, string>} tags - Tag name to value.
 * @property {EndpointStats} [stats] - Present in the list of endpoints only.
 * @property {Warning[]} [warnings] - Hints about the template, present when it was saved.
 * @property {string} created_at - When it was created, as an ISO time.
 * @property {string} updated_at - When it last changed, as an ISO time.
 */

/**
 * One message the relay sent or tried to send.
 *
 * @typedef {object} Delivery
 * @property {string} id - The delivery id.
 * @property {string} endpoint_id - The endpoint it belongs to.
 * @property {string} request_id - The received alert that started it.
 * @property {string} rule_name - The rule that produced it.
 * @property {string} provider - The service it was sent through.
 * @property {string} source - The sender kind.
 * @property {'pending'|'leased'|'delivered'|'dead'|'muted'|'suppressed'} status - Where it stands.
 * @property {number} attempts - How many tries were made.
 * @property {number} max_attempts - How many tries are allowed.
 * @property {number} alert_count - How many alerts the message covers.
 * @property {string} message_preview - The first part of the message text.
 * @property {string} [message] - The whole message text, in the detail view only.
 * @property {string} last_error - The last error text, or an empty string.
 * @property {string} last_error_kind - A short machine name for the last error.
 * @property {string} dead_reason - Why it was given up on, or an empty string.
 * @property {boolean} is_test - True for a test message.
 * @property {string} created_at - When it was queued, as an ISO time.
 * @property {string} delivered_at - When it was delivered, as an ISO time, or empty.
 * @property {Object<string, string>} [tags] - Tags of the endpoint at that time, in the detail view only.
 * @property {DeliveryAttempt[]} [attempts_log] - Every try, in the detail view only.
 */

/**
 * One try to send a message.
 *
 * @typedef {object} DeliveryAttempt
 * @property {number} attempt_no - The number of the try, from 1.
 * @property {string} started_at - When it began, as an ISO time.
 * @property {number} duration_ms - How long it took.
 * @property {string} outcome - `ok`, `permanent`, or another outcome name.
 * @property {string} error - The error text, or an empty string.
 * @property {number} http_status - The status the destination answered with, or 0.
 */

/**
 * An alert as it was received, kept for a few days.
 *
 * @typedef {object} RequestRow
 * @property {string} id - The received alert id.
 * @property {string} endpoint_id - The endpoint that received it.
 * @property {string} received_at - When it arrived, as an ISO time.
 * @property {string} source - The sender kind.
 * @property {Object<string, string>} [tags] - The tags that were matched.
 */

/**
 * A chat, contact or group that a connection can reach.
 *
 * @typedef {object} Destination
 * @property {string} value - What to store as the destination, such as a chat id or a number.
 * @property {'group'|'supergroup'|'channel'|'contact'|'private'} kind - What sort of chat it is.
 * @property {string} name - The name as the other service shows it. It may hold anything.
 * @property {string} detail - A second line such as a member count or a phone number.
 */

/**
 * The answer of the list of destinations.
 *
 * @typedef {object} DestinationList
 * @property {Destination[]} items - The chats found.
 * @property {string} note - Help text from the server, possibly empty.
 * @property {string} fetched_at - When the list was read, as an ISO time.
 * @property {boolean} cached - True when the answer came from the cache (a refresh was too soon).
 */

/**
 * The state of the WhatsApp link, as the WhatsApp page and other pages read it.
 *
 * @typedef {object} WhatsAppStatus
 * @property {string} state - `connected`, `pairing`, `logged_out` or `disconnected`.
 * @property {boolean} paired - True when a phone has been linked.
 * @property {string} phone - The linked number without a plus sign, or empty.
 * @property {string} pushName - The name shown on the linked phone, or empty.
 * @property {string} reason - Why it is disconnected, or empty.
 */

/**
 * A saved login to a messaging service, for example a Telegram bot.
 *
 * @typedef {object} Connection
 * @property {string} id - The connection id.
 * @property {string} provider - The service, such as `telegram`.
 * @property {string} name - The name the person gave it.
 * @property {string} secret_hint - The last characters of its token.
 * @property {string} created_at - When it was added, as an ISO time.
 */

/**
 * One condition of a rule.
 *
 * @typedef {object} RuleCondition
 * @property {string} field - What it looks at, such as `label.severity`, `annotation.summary`, `tag.env` or `receiver`.
 * @property {string} op - The comparison, such as `eq` or `exists`.
 * @property {string} [value] - The value to compare with.
 * @property {string[]} [values] - Several values, for `in` style comparisons.
 */

/**
 * A rule that decides what happens to an alert before it is sent.
 *
 * @typedef {object} Rule
 * @property {string} id - The rule id.
 * @property {string} name - The name the person gave it.
 * @property {boolean} enabled - False while the rule is off.
 * @property {{all?: RuleCondition[], any?: RuleCondition[]}} match - The conditions.
 * @property {'deliver'|'mute'|'drop'} action - What to do when it matches.
 * @property {boolean} continue - True to go on with the next rule after this one.
 * @property {string} [template] - A message text for this rule only.
 * @property {Warning[]} [warnings] - Hints found when it was saved.
 */

/**
 * The reason an API call failed, as the `AR.api` helper throws it.
 *
 * @typedef {Error & {status: number, code: string, fields: Object<string, string>, retryAfter: number}} ApiError
 */

/**
 * A text field built by `ui.text`, `ui.select` or `ui.field`: a wrapper element that holds the label, the control and
 * the help and error text.
 *
 * @typedef {HTMLElement} FormField
 */

/**
 * What the `AR.h` builder accepts as an attribute map: plain attributes, `class`, `text`, and event handlers
 * written as `onclick: function`.
 *
 * @typedef {Object<string, *>} Attrs
 */

/**
 * A child passed to `AR.h`: a node, a string, a number, an array of children, or nothing.
 *
 * @typedef {Node|string|number|null|undefined|Array<Node|string|number|null|undefined>} Child
 */

/**
 * A starter message text offered in the template editor.
 *
 * @typedef {object} StarterTemplate
 * @property {string} id - A short name such as `minimal`.
 * @property {string} label - What the person sees.
 * @property {string} description - One sentence about it.
 * @property {string} template - The text itself.
 */

/**
 * A messaging service the server offers, from the meta response.
 *
 * @typedef {object} Provider
 * @property {string} name - The service name, such as `telegram`.
 * @property {string} [label] - The name to show.
 * @property {boolean} enabled - True when the service is turned on.
 * @property {Array<{key: string, label?: string, type?: string, enum?: string[], help?: string, def?: string}>} [fields] - Extra destination fields.
 * @property {Object<string, StarterTemplate[]>} [starter_templates] - Starter texts by source.
 */

/**
 * One page of the message list. `total` counts every message that matches the filters, not only this page.
 *
 * @typedef {object} DeliveryList
 * @property {Delivery[]} items - The messages of this page, newest first.
 * @property {string} next_cursor - Where the next (older) page starts, or an empty string on the last page.
 * @property {number} total - How many messages match the filters in all.
 */

/**
 * One page of received alerts. `total` counts every request that matches the filters, not only this page.
 *
 * @typedef {object} RequestList
 * @property {RequestRow[]} items - The requests of this page, newest first.
 * @property {string} next_cursor - Where the next (older) page starts, or an empty string on the last page.
 * @property {number} total - How many requests match the filters in all.
 */

/**
 * The numbers behind the Home page, from `GET /dashboard`. All counts are for the time window.
 *
 * @typedef {object} DashboardStats
 * @property {'24h'|'7d'|'30d'} window - The window that was asked for.
 * @property {string} since - Where the window starts, as an ISO time.
 * @property {string} generated_at - When the numbers were counted, as an ISO time.
 * @property {{total: number, delivered: number, waiting: number, failed: number, skipped: number}} messages - Messages by outcome (test messages are left out).
 * @property {{total: number, accepted: number, ignored: number, rejected: number}} requests - Webhook calls by outcome.
 * @property {{total: number, enabled: number}} endpoints - How many endpoints exist and how many are turned on.
 * @property {{received: number}} alerts - How many alerts arrived.
 */
