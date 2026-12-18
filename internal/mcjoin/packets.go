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

package mcjoin

// The packet ids of playProtocol, Minecraft 26.3, the version the pinned Purpur
// and Canvas speak. They move with nearly every release; the login ids and the
// configuration ids in mcjoin.go hold across versions.
//
// They come from the packet report of the pinned server's data generator,
//
//	java -DbundlerMainClass=net.minecraft.data.Main -jar cache/mojang_26.3.jar --reports --output <dir>
//
// which writes <dir>/reports/packets.json, and entityTypePlayer from
// reports/registries.json beside it. The layouts the client reads and writes
// follow the stream codecs of the packet classes in the same jar
// (javap -c on META-INF/versions/26.3/server-26.3.jar). On a version bump,
// regenerate the report and compare every line of this table.
const (
	playProtocol = 777

	// Configuration state, clientbound then serverbound.
	idConfigurationPing             = 0x05
	idConfigurationFinish           = 0x03
	idConfigurationKnownPacks       = 0x0f
	idConfigurationPong             = 0x05
	idConfigurationFinishAnswer     = 0x03
	idConfigurationKnownPacksAnswer = 0x07

	// Play state, clientbound.
	idPlayAddEntity          = 0x01
	idPlayChunkBatchFinished = 0x0b
	idPlayCommandSuggestions = 0x0f
	idPlayCookieRequest      = 0x15
	idPlayDisconnect         = 0x20
	idPlayDisguisedChat      = 0x21
	idPlayKeepAlive          = 0x2d
	idPlayLogin              = 0x32
	idPlayPing               = 0x3e
	idPlayPlayerChat         = 0x42
	idPlayPlayerInfoRemove   = 0x46
	idPlayPlayerInfoUpdate   = 0x47
	idPlayPlayerPosition     = 0x49
	idPlayRemoveEntities     = 0x4e
	idPlayRespawn            = 0x54
	idPlayActionBar          = 0x59
	idPlaySetHealth          = 0x6a
	idPlayStartConfiguration = 0x78
	idPlayStoreCookie        = 0x7a
	idPlaySystemChat         = 0x7c
	idPlayTransfer           = 0x84

	// Play state, serverbound.
	idPlayAcceptTeleport     = 0x00
	idPlayChatCommand        = 0x07
	idPlayChat               = 0x09
	idPlayChunkBatchReceived = 0x0b
	idPlayClientCommand      = 0x0c
	idPlayCommandSuggestion  = 0x0f
	idPlayAcknowledgeConfig  = 0x10
	idPlayCookieResponse     = 0x15
	idPlayKeepAliveAnswer    = 0x1c
	idPlayMoveStatusOnly     = 0x21
	idPlayPlayerLoaded       = 0x2c
	idPlayPong               = 0x2d

	// minecraft:player in the entity_type registry.
	entityTypePlayer = 159
)
