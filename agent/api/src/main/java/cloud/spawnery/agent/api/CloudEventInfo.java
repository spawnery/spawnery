/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cloud.spawnery.agent.api;

import java.util.Objects;

/**
 * One thing that happened in the cloud.
 *
 * <p>One per transition, not the collapsed summary a player sees in chat. The
 * {@code message} is the same sentence {@code kubectl get events} shows for
 * this event.
 *
 * <p>{@code equals}, {@code hashCode} and {@code toString} cover {@code reason}
 * and {@code match} as well, so an event built with the five-argument
 * constructor does not equal a received {@code MatchEnded}.
 *
 * @param kind the operator's reason, in UpperCamelCase — {@code
 *     ReadyGatePassed}, {@code PodRejected}. A string and not an enum, because
 *     the operator's vocabulary gains values. Match on the ones you know and
 *     pass the rest through.
 * @param subject what the event is about — a server name, or a group name for
 *     an event about a group.
 * @param group the group the subject belongs to, or the subject itself when
 *     the event is about a group. Never empty.
 * @param warning whether this is the ordinary case or the one somebody should
 *     look at.
 * @param reason why a match ended, for {@code MatchEnded}: {@code finished},
 *     {@code ended by request}, {@code server lost}, {@code retired} or
 *     {@code surplus}. Empty for every other kind, and from an operator that
 *     does not send it.
 * @param match the id of the match, for {@code MatchStarted} and {@code
 *     MatchEnded}, the same id {@link MatchInfo#id()} gives. Empty for every
 *     other kind, and from an operator that does not send it.
 */
public record CloudEventInfo(
        String kind, String subject, String group, String message, boolean warning, String reason, String match) {
    public CloudEventInfo {
        Objects.requireNonNull(kind, "kind");
        Objects.requireNonNull(subject, "subject");
        Objects.requireNonNull(group, "group");
        Objects.requireNonNull(message, "message");
        reason = reason == null ? "" : reason;
        match = match == null ? "" : match;
    }

    /** The record as it was before {@code reason} and {@code match}, which it reads as empty. */
    public CloudEventInfo(String kind, String subject, String group, String message, boolean warning) {
        this(kind, subject, group, message, warning, "", "");
    }
}
