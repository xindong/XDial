import { fileIo } from '@kit.CoreFileKit';
import { writeSetting } from './DisplaySettings';

export enum Option {
  NotifyDrop = 'notify-drop',
  NotifyScene = 'notify-scene',
  OnOpen = 'on-open',
  OnDrop = 'on-drop',
  OnNetwork = 'on-network',
  Automatic = 'auto-scene',
  LocationScenes = 'location-scenes',
}

// Read through the file on each transition. UI and VPN run in separate processes.
export function enabled(dir: string, key: Option): boolean {
  const path = dir + '/vpn-option-' + key;
  try {
    if (fileIo.accessSync(path)) return fileIo.readTextSync(path) === '1';
  } catch {
    // Unreadable preferences must never initiate a connection.
    return false;
  }
  return key === Option.Automatic || key === Option.OnDrop || key === Option.OnNetwork;
}

export function setOption(dir: string, key: Option, on: boolean): void {
  writeSetting(dir + '/vpn-option-' + key, on ? '1' : '0');
}

// The UI process can rebuild its page or window without a new cold launch.
let firstOpen = true;
export function takeColdLaunch(dir: string): boolean {
  if (!firstOpen) return false;
  firstOpen = false;
  return enabled(dir, Option.OnOpen);
}
