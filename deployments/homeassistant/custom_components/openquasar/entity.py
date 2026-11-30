"""Shared device identity and capability-aware entity setup."""

from aiohttp import ClientError
from homeassistant.core import callback
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.device_registry import DeviceInfo
from homeassistant.helpers.update_coordinator import CoordinatorEntity


class OpenQuasarEntity(CoordinatorEntity):
    _attr_has_entity_name = True

    def __init__(self, coordinator, device, key, name):
        super().__init__(coordinator)
        self.device_id = device["id"]
        identity = f"{coordinator.config_entry.entry_id}:{self.device_id}"
        self._attr_unique_id = f"{identity}:{key}"
        self._attr_name = name
        self._attr_device_info = DeviceInfo(
            identifiers={("openquasar", identity)}, name=device["name"],
            manufacturer="OpenQuasar", model=device.get("model"),
        )

    @property
    def device(self):
        return (self.coordinator.data or {}).get(self.device_id, {})

    @property
    def state_values(self):
        return self.device.get("state", {})

    @property
    def caps(self):
        return self.device.get("capabilities", {})

    @property
    def available(self):
        return super().available and self.device.get("online", False)

    async def service(self, name, data=None):
        if not self.available:
            raise HomeAssistantError("OpenQuasar device is offline")
        try:
            await self.coordinator.api.service(self.device_id, name, data)
        except (ClientError, TimeoutError, ValueError) as exc:
            raise HomeAssistantError("OpenQuasar command failed") from exc
        await self.coordinator.async_request_refresh()


def add_on_discovery(entry, add_entities, factory):
    coordinator = entry.runtime_data
    known = set()

    @callback
    def update():
        entities = []
        for device in (coordinator.data or {}).values():
            for key, build in factory(device):
                identity = (device["id"], key)
                if identity not in known:
                    entities.append(build(coordinator, device))
                    known.add(identity)
        if entities:
            add_entities(entities)

    update()
    entry.async_on_unload(coordinator.async_add_listener(update))
