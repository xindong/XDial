import { commonEventManager as events } from '@kit.BasicServicesKit';

// Private, non-sticky events. A query must never launch an inactive extension.
export class SessionChannel {
  private subscription?: events.CommonEventSubscriber;
  private revision: number = 0;
  private closed: boolean = false;

  private bundle: string;
  constructor(bundle: string) { this.bundle = bundle; }

  async listen(topic: string, receive: (data: string) => void): Promise<void> {
    if (this.closed) return;
    const revision = ++this.revision;
    const sub = events.createSubscriberSync({
      events: [this.bundle + '.' + topic],
      publisherBundleName: this.bundle
    });
    // Keep the last working subscription until the replacement is ready.
    try {
      await events.subscribeToEvent(sub, message => {
        if (!this.closed && this.subscription === sub && message.data) receive(message.data);
      });
    } catch {
      this.retire(sub);
      throw new Error('Event subscription failed');
    }
    // The native completion callback still owns the subscriber mutex during
    // promise microtasks. Do not resume callers inside that callback.
    await new Promise<void>(resolve => { setTimeout(() => resolve(), 0); });
    if (this.closed || revision !== this.revision) {
      this.retire(sub);
      return;
    }
    const old = this.subscription;
    this.subscription = sub;
    if (old) this.retire(old);
  }

  private retire(sub: events.CommonEventSubscriber): void {
    // ALN-AL00 API 26 can hold the native subscriber mutex while resolving
    // subscribeToEvent. Retire on a new event-loop turn, never in that continuation.
    setTimeout(() => {
      try { events.unsubscribe(sub); } catch {}
    }, 0);
  }

  send(topic: string, data: string): void {
    if (!this.closed) {
      try {
        events.publish(this.bundle + '.' + topic, { bundleName: this.bundle, data: data }, () => {});
      } catch {
        // Delivery is best effort. A missing reply expires at the host.
      }
    }
  }

  close(): void {
    this.closed = true;
    const sub = this.subscription;
    this.subscription = undefined;
    if (sub) this.retire(sub);
  }
}
