"""Availability, hardware microphone mute and timer alarm sensors."""

from functools import partial

from homeassistant.components.binary_sensor import BinarySensorDeviceClass, BinarySensorEntity

from .entity import OpenQuasarEntity, add_on_discovery


def candidates(device):
    st = device.get("state", {})
    yield "online", partial(OpenQuasarBinarySensor, key="online", name="Online")
    if "mic_muted" in st:
        yield "mic_muted", partial(OpenQuasarBinarySensor, key="mic_muted", name="Microphone muted")
    if device.get("capabilities", {}).get("device.timers"):
        yield "alarm_ringing", partial(OpenQuasarBinarySensor, key="alarm_ringing", name="Alarm ringing")
    if "battery_charging" in st:
        yield "battery_charging", partial(OpenQuasarBinarySensor, key="battery_charging", name="Battery charging")
    if "battery_is_pd" in st:
        yield "battery_is_pd", partial(OpenQuasarBinarySensor, key="battery_is_pd", name="USB PD active")
    if "multiroom_encrypted" in st:
        yield "multiroom_encrypted", partial(OpenQuasarBinarySensor, key="multiroom_encrypted", name="Multiroom encrypted")


async def async_setup_entry(hass, entry, async_add_entities):
    add_on_discovery(entry, async_add_entities, candidates)


class OpenQuasarBinarySensor(OpenQuasarEntity, BinarySensorEntity):
    def __init__(self, coordinator, device, key, name):
        super().__init__(coordinator, device, key, name)
        self.key = key
        if key == "online":
            self._attr_device_class = BinarySensorDeviceClass.CONNECTIVITY
        elif key == "battery_charging":
            self._attr_device_class = BinarySensorDeviceClass.BATTERY_CHARGING

    @property
    def available(self):
        if self.key == "online":
            return self.coordinator.last_update_success and bool(self.device)
        return super().available and self.key in self.state_values

    @property
    def is_on(self):
        if self.key == "online":
            return self.device.get("online")
        return self.state_values.get(self.key)
