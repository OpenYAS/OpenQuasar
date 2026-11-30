import type {Scalar, Setting} from './types';

export function editable(setting: Setting): boolean {
  return setting.writable && !setting.secret && !setting.write_only;
}

export function parseSetting(setting: Setting, input: string | boolean): Scalar {
  if (!editable(setting)) throw new Error('Недоступно для записи.');
  if (setting.type === 'boolean') {
    if (typeof input !== 'boolean') throw new Error('Ожидается логическое значение.');
    return input;
  }
  if (typeof input !== 'string') throw new Error('Ожидается текстовое значение.');
  if (setting.options?.length && !setting.options.includes(input)) throw new Error('Выберите доступный вариант.');
  if (setting.type === 'string') return input;
  if (setting.type !== 'integer' && setting.type !== 'float') throw new Error('Неизвестный тип настройки.');
  const value = input.trim() ? Number(input) : NaN;
  if (!Number.isFinite(value) || (setting.type === 'integer' && !Number.isSafeInteger(value))) {
    throw new Error(setting.type === 'integer' ? 'Введите целое число.' : 'Введите число.');
  }
  const min = setting.min_float ?? setting.min;
  const max = setting.max_float ?? setting.max;
  if ((min !== undefined && value < min) || (max !== undefined && value > max)) {
    throw new Error('Значение вне разрешённого диапазона.');
  }
  return value;
}
