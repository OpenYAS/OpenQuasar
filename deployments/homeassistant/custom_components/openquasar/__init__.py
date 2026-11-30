"""Home Assistant configuration entry and OpenQuasar state coordinator."""

import logging
from datetime import timedelta

from aiohttp import ClientError, ClientResponseError
from homeassistant.const import Platform
from homeassistant.exceptions import ConfigEntryAuthFailed
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed

from .api import OpenQuasarAPI

PLATFORMS = [Platform.MEDIA_PLAYER, Platform.BINARY_SENSOR, Platform.SENSOR, Platform.BUTTON]
LOGGER = logging.getLogger(__name__)


class OpenQuasarCoordinator(DataUpdateCoordinator):
    def __init__(self, hass, entry):
        super().__init__(hass, LOGGER, config_entry=entry, name="OpenQuasar",
                         update_interval=timedelta(seconds=20), always_update=False)
        self.api = OpenQuasarAPI(async_get_clientsession(hass), entry.data["url"], entry.data["token"])

    async def _async_update_data(self):
        try:
            return await self.api.snapshot()
        except ClientResponseError as exc:
            if exc.status in (401, 403):
                raise ConfigEntryAuthFailed("OpenQuasar admin token was rejected") from exc
            raise UpdateFailed("OpenQuasar returned an HTTP error") from exc
        except (ClientError, TimeoutError, ValueError) as exc:
            raise UpdateFailed("Unable to read OpenQuasar device state") from exc


async def async_setup_entry(hass, entry):
    coordinator = OpenQuasarCoordinator(hass, entry)
    await coordinator.async_config_entry_first_refresh()
    entry.runtime_data = coordinator
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    entry.async_create_background_task(
        hass, coordinator.api.watch(coordinator.async_request_refresh), "OpenQuasar SSE"
    )
    return True


async def async_unload_entry(hass, entry):
    return await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
