// Only closed categories and checked numbers may reach the diagnostics surface.
export function networkName(type: string): string {
  switch (type) {
    case 'wifi': return 'Wi-Fi';
    case 'cellular': return '蜂窝网络';
    case 'ethernet': return '以太网';
    case 'other': return '其他网络';
    default: return '—';
  }
}

export function trafficTotal(bytes: number): string {
  if (!Number.isSafeInteger(bytes) || bytes < 0) return '—';
  let value = bytes;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return value.toFixed(unit === 0 ? 0 : 1) + ' ' + units[unit];
}

export class Diagnostics {
  network: string;
  epoch: number;
  uploaded: string = '—';
  downloaded: string = '—';

  constructor(network: string, epoch: number) {
    this.network = networkName(network);
    this.epoch = epoch;
  }
}
