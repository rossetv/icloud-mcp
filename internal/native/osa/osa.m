#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>
#include "osa.h"

static volatile int stopRequested = 0;

void osaRunLoop(void) {
  while (!stopRequested) {
    CFRunLoopRunInMode(kCFRunLoopDefaultMode, 1.0, false);
  }
}

void osaStopLoop(void) {
  stopRequested = 1;
  // Wakes the loop so it sees the flag at once.
  dispatch_async(dispatch_get_main_queue(), ^{ CFRunLoopStop(CFRunLoopGetMain()); });
}

static NSException *bad(NSString *why) {
  return [NSException exceptionWithName:@"osa" reason:why userInfo:nil];
}

static NSAppleEventDescriptor *toDesc(id v) {
  if (v == nil || v == [NSNull null]) {
    return [NSAppleEventDescriptor descriptorWithEnumCode:'msng'];
  }
  if (![v isKindOfClass:[NSDictionary class]] || [v count] != 1) @throw bad(@"bad argument");
  NSString *tag = [v allKeys][0];
  id val = v[tag];
  if ([tag isEqualToString:@"s"]) {
    return [NSAppleEventDescriptor descriptorWithString:val];
  } else if ([tag isEqualToString:@"i"]) {
    int64_t n = [val longLongValue];
    if (n >= INT32_MIN && n <= INT32_MAX) return [NSAppleEventDescriptor descriptorWithInt32:(int32_t)n];
    return [NSAppleEventDescriptor descriptorWithDescriptorType:'comp' bytes:&n length:sizeof n];
  } else if ([tag isEqualToString:@"f"]) {
    double d = [val doubleValue];
    return [NSAppleEventDescriptor descriptorWithDescriptorType:'doub' bytes:&d length:sizeof d];
  } else if ([tag isEqualToString:@"b"]) {
    return [NSAppleEventDescriptor descriptorWithBoolean:[val boolValue]];
  } else if ([tag isEqualToString:@"d"]) {
    return [NSAppleEventDescriptor descriptorWithDate:[NSDate dateWithTimeIntervalSince1970:[val doubleValue]]];
  } else if ([tag isEqualToString:@"l"]) {
    NSAppleEventDescriptor *l = [NSAppleEventDescriptor listDescriptor];
    NSInteger i = 1;
    for (id e in val) [l insertDescriptor:toDesc(e) atIndex:i++];
    return l;
  } else if ([tag isEqualToString:@"r"]) {
    NSAppleEventDescriptor *fields = [NSAppleEventDescriptor listDescriptor];
    NSInteger i = 1;
    for (NSString *k in [[val allKeys] sortedArrayUsingSelector:@selector(compare:)]) {
      [fields insertDescriptor:[NSAppleEventDescriptor descriptorWithString:k] atIndex:i++];
      [fields insertDescriptor:toDesc(val[k]) atIndex:i++];
    }
    NSAppleEventDescriptor *r = [NSAppleEventDescriptor recordDescriptor];
    [r setDescriptor:fields forKeyword:'usrf'];
    return r;
  }
  @throw bad(@"bad argument");
}

static NSString *fourCC(OSType t) {
  char c[5] = {(char)(t >> 24), (char)(t >> 16), (char)(t >> 8), (char)t, 0};
  return [NSString stringWithCString:c encoding:NSMacOSRomanStringEncoding] ?: @"";
}

static id fromDesc(NSAppleEventDescriptor *d) {
  switch (d.descriptorType) {
    case typeNull:
      return [NSNull null];
    case 'utxt': case 'TEXT': case 'utf8':
      return @{@"s": d.stringValue ?: @""};
    case 'long': case 'shor': case 'comp': case 'magn': case 'sing': case 'doub': case 'exte': {
      BOOL isInt = d.descriptorType == 'long' || d.descriptorType == 'shor' ||
                   d.descriptorType == 'comp' || d.descriptorType == 'magn';
      if (isInt) {
        int64_t n = 0;
        NSAppleEventDescriptor *c = [d coerceToDescriptorType:'comp'];
        if (c == nil || c.data.length != sizeof n) @throw bad(@"bad integer");
        [c.data getBytes:&n length:sizeof n];
        return @{@"i": @(n)};
      }
      double x = 0;
      NSAppleEventDescriptor *c = [d coerceToDescriptorType:'doub'];
      if (c == nil || c.data.length != sizeof x) @throw bad(@"bad real");
      [c.data getBytes:&x length:sizeof x];
      if (isnan(x) || isinf(x)) @throw bad(@"bad real");
      return @{@"f": @(x)};
    }
    case 'true':
      return @{@"b": @YES};
    case 'fals':
      return @{@"b": @NO};
    case 'bool':
      return @{@"b": @(d.booleanValue)};
    case 'ldt ':
      return @{@"d": @((int64_t)[d.dateValue timeIntervalSince1970])};
    case 'list': {
      NSMutableArray *a = [NSMutableArray array];
      for (NSInteger i = 1; i <= d.numberOfItems; i++) [a addObject:fromDesc([d descriptorAtIndex:i])];
      return @{@"l": a};
    }
    case 'reco': {
      NSMutableDictionary *m = [NSMutableDictionary dictionary];
      for (NSInteger i = 1; i <= d.numberOfItems; i++) {
        AEKeyword k = [d keywordForDescriptorAtIndex:i];
        NSAppleEventDescriptor *item = [d descriptorAtIndex:i];
        if (k == 'usrf') {
          for (NSInteger j = 1; j + 1 <= item.numberOfItems; j += 2) {
            m[[item descriptorAtIndex:j].stringValue ?: @""] = fromDesc([item descriptorAtIndex:j + 1]);
          }
        } else {
          m[fourCC(k)] = fromDesc(item);
        }
      }
      return @{@"r": m};
    }
    case 'enum':
      if (d.enumCodeValue == 'msng') return [NSNull null];
      return @{@"s": fourCC(d.enumCodeValue)};
    case 'alis': case 'fsrf': case 'furl': case 'fss ': {
      NSAppleEventDescriptor *c = [d coerceToDescriptorType:'furl'];
      NSString *p = c.fileURLValue.path;
      if (p == nil) @throw bad(@"bad file");
      return @{@"s": p};
    }
    default: {
      NSString *s = d.stringValue;
      return s ? @{@"s": s} : [NSNull null];
    }
  }
}

static char *cstr(NSString *s) { return strdup(s.UTF8String ?: ""); }

void *osaCompile(const char *source, char **errMsg) {
  @autoreleasepool {
  @try {
    NSAppleScript *sc = [[NSAppleScript alloc] initWithSource:[NSString stringWithUTF8String:source]];
    __block BOOL ok = NO;
    __block NSDictionary *ei = nil;
    void (^work)(void) = ^{
      @try {
        NSDictionary *e = nil;
        ok = [sc compileAndReturnError:&e];
        ei = e;
      } @catch (NSException *ex) {
        ok = NO;
        ei = @{NSAppleScriptErrorMessage: ex.reason ?: ex.name};
      }
    };
    if ([NSThread isMainThread]) work(); else dispatch_sync(dispatch_get_main_queue(), work);
    if (!ok) {
      *errMsg = cstr(ei[NSAppleScriptErrorMessage] ?: @"compile failed");
      return NULL;
    }
    return (void *)CFBridgingRetain(sc);
  } @catch (NSException *e) {
    *errMsg = cstr(e.reason ?: e.name);
    return NULL;
  }
  }
}

int osaCall(void *script, const char *handler, const char *argsJSON, char **out, int *errNum, char **errMsg) {
  __block int rc = 1;
  __block char *res = NULL, *em = NULL;
  __block int en = 0;
  void (^work)(void) = ^{
    @autoreleasepool {
    @try {
      NSAppleScript *sc = (__bridge NSAppleScript *)script;
      NSData *data = [NSData dataWithBytes:argsJSON length:strlen(argsJSON)];
      id args = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
      if (![args isKindOfClass:[NSArray class]]) @throw bad(@"bad arguments");
      NSAppleEventDescriptor *list = [NSAppleEventDescriptor listDescriptor];
      NSInteger i = 1;
      for (id a in args) [list insertDescriptor:toDesc(a) atIndex:i++];
      NSAppleEventDescriptor *ev = [NSAppleEventDescriptor appleEventWithEventClass:'ascr' eventID:'psbr'
        targetDescriptor:[NSAppleEventDescriptor nullDescriptor] returnID:kAutoGenerateReturnID transactionID:kAnyTransactionID];
      [ev setParamDescriptor:[NSAppleEventDescriptor descriptorWithString:[NSString stringWithUTF8String:handler]] forKeyword:'snam'];
      [ev setParamDescriptor:list forKeyword:'----'];
      NSDictionary *ei = nil;
      NSAppleEventDescriptor *r = [sc executeAppleEvent:ev error:&ei];
      if (r == nil) {
        en = [ei[NSAppleScriptErrorNumber] intValue];
        em = cstr(ei[NSAppleScriptErrorMessage] ?: @"");
        return;
      }
      id v = fromDesc(r);
      NSData *j = [NSJSONSerialization dataWithJSONObject:@[v] options:0 error:nil];
      if (j == nil) @throw bad(@"bad result");
      res = strndup(j.bytes, j.length);
      rc = 0;
    } @catch (NSException *e) {
      en = 0;
      em = cstr(e.reason ?: e.name);
    }
    }
  };
  @autoreleasepool {
    if ([NSThread isMainThread]) work(); else dispatch_sync(dispatch_get_main_queue(), work);
  }
  *out = res; *errNum = en; *errMsg = em;
  return rc;
}
