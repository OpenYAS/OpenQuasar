"""A media player backed by the station's declared OpenQuasar capabilities."""

from homeassistant.components.media_player import MediaPlayerEntity, MediaPlayerEntityFeature, MediaPlayerState

from .entity import OpenQuasarEntity, add_on_discovery

PLAYBACK = "audio.playback"
VOLUME = "audio.volume"
MUTE = "audio.mute"


def candidates(device):
    caps = device.get("capabilities", {})
    if any(caps.get(key) for key in (PLAYBACK, VOLUME, MUTE)):
        yield "player", OpenQuasarPlayer


async def async_setup_entry(hass, entry, async_add_entities):
    add_on_discovery(entry, async_add_entities, candidates)


class OpenQuasarPlayer(OpenQuasarEntity, MediaPlayerEntity):
    def __init__(self, coordinator, device):
        super().__init__(coordinator, device, "player", None)

    @property
    def supported_features(self):
        features = MediaPlayerEntityFeature(0)
        if self.caps.get(PLAYBACK):
            features |= (MediaPlayerEntityFeature.PLAY | MediaPlayerEntityFeature.PAUSE |
                         MediaPlayerEntityFeature.STOP | MediaPlayerEntityFeature.NEXT_TRACK |
                         MediaPlayerEntityFeature.PREVIOUS_TRACK)
        if self.caps.get(VOLUME):
            features |= MediaPlayerEntityFeature.VOLUME_SET
        if self.caps.get(MUTE):
            features |= MediaPlayerEntityFeature.VOLUME_MUTE
        return features

    @property
    def state(self):
        playing = self.state_values.get("playing")
        if playing is not None:
            return MediaPlayerState.PLAYING if playing else MediaPlayerState.IDLE
        return None

    @property
    def volume_level(self):
        volume = self.state_values.get("volume")
        return volume / 100 if volume is not None else None

    @property
    def is_volume_muted(self):
        return self.state_values.get("muted")

    @property
    def media_title(self):
        return self.state_values.get("track", {}).get("title")

    @property
    def media_artist(self):
        return self.state_values.get("track", {}).get("artist")

    @property
    def source(self):
        return self.state_values.get("track", {}).get("provider") or self.state_values.get("media_source")

    async def async_media_play(self):
        await self.service("media_play")

    async def async_media_pause(self):
        await self.service("media_pause")

    async def async_media_stop(self):
        await self.service("media_stop")

    async def async_media_next_track(self):
        await self.service("media_next_track")

    async def async_media_previous_track(self):
        await self.service("media_previous_track")

    async def async_set_volume_level(self, volume):
        await self.service("volume_set", {"volume": round(100 * volume)})

    async def async_mute_volume(self, mute):
        await self.service("volume_mute", {"muted": mute})
