using Microsoft.Extensions.DependencyInjection;
using Shop.App;
using Shop.Domain.Customers;
using Shop.Infrastructure.Composition;

using var provider = new ServiceCollection()
    .AddShop()
    .AddSingleton<CheckoutService>()
    .BuildServiceProvider();

var order = new Order(new Customer("Ada", 120));
order.Add(new("Book", new(30m)));

Console.WriteLine(Help.Banner());
provider.GetRequiredService<CheckoutService>().Checkout(order);
