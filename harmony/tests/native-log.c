#include "android/log.h"

int main(void) {
    __android_log_print(ANDROID_LOG_ERROR, "private-tag", "%s", "private-message");
    __android_log_write(ANDROID_LOG_WARN, "private-tag", "private-message");
    return 0;
}
